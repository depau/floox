// Derived from Aragonite Alexandria Server internal/boox/{manage,config,session,channels}.go, Apache-2.0.
// Package sg provisions the disposable Couchbase and Sync Gateway stack that
// the import-gateway test seeds. Floox itself never talks to Sync Gateway
// except through import-gateway.
package sg

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config uses Couchbase RBAC credentials for the Gateway Admin API. Community
// Edition requires Full Admin. CouchbaseURL is optional on an existing cluster.
type Config struct {
	AdminURL, Username, Password, Database             string
	CouchbaseURL, CouchbaseUsername, CouchbasePassword string
}

type UpstreamError struct{ Status int }

func (e UpstreamError) Error() string { return fmt.Sprintf("gateway upstream status %d", e.Status) }

var httpClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func request(ctx context.Context, base, user, password, method, path string, body, out any) error {
	var reader io.Reader
	contentType := "application/json"
	if form, ok := body.(url.Values); ok {
		reader, contentType = strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, reader)
	if err != nil {
		return err
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return UpstreamError{res.StatusCode}
	}
	if out == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (c Config) gateway(ctx context.Context, method, path string, body, out any) error {
	return request(ctx, c.AdminURL, c.Username, c.Password, method, "/"+c.Database+path, body, out)
}

// SetupCouchbase initializes an unconfigured single node and creates the
// dedicated bucket. It never resets an initialized cluster or existing bucket.
// Call this before starting Gateway, which needs the cluster at startup.
func SetupCouchbase(ctx context.Context, c Config) error {
	u, p := c.CouchbaseUsername, c.CouchbasePassword
	if u == "" {
		u, p = c.Username, c.Password
	}
	var pools struct {
		Pools []json.RawMessage `json:"pools"`
	}
	if err := request(ctx, c.CouchbaseURL, u, p, "GET", "/pools", nil, &pools); err != nil {
		return err
	}
	if len(pools.Pools) == 0 {
		// These Couchbase endpoints accept form bodies, not JSON. Do not set
		// hostname to the host-side mapped address: Gateway connects inside Docker.
		form := url.Values{
			"clusterName": {"floox"}, "username": {u}, "password": {p},
			"port": {"SAME"}, "services": {"kv"}, "memoryQuota": {"512"},
		}
		if err := request(ctx, c.CouchbaseURL, "", "", "POST", "/clusterInit", form, nil); err != nil {
			return fmt.Errorf("couchbase cluster init: %w", err)
		}
	}
	path := "/pools/default/buckets/" + url.PathEscape(c.Database)
	var bucket struct {
		Nodes []struct {
			Status string `json:"status"`
		} `json:"nodes"`
	}
	err := request(ctx, c.CouchbaseURL, u, p, "GET", path, nil, &bucket)
	if err != nil {
		var status UpstreamError
		if !errors.As(err, &status) || status.Status != 404 {
			return err
		}
		form := url.Values{
			"name": {c.Database}, "bucketType": {"membase"}, "ramQuotaMB": {"256"},
			"replicaNumber": {"0"}, "replicaIndex": {"0"},
		}
		if err := request(ctx, c.CouchbaseURL, u, p, "POST", "/pools/default/buckets", form, nil); err != nil {
			return fmt.Errorf("couchbase bucket create: %w", err)
		}
	}
	// Bucket provisioning is asynchronous. Wait only for this known transition.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := request(ctx, c.CouchbaseURL, u, p, "GET", path, nil, &bucket); err != nil {
			return err
		}
		healthy := len(bucket.Nodes) != 0
		for _, node := range bucket.Nodes {
			healthy = healthy && node.Status == "healthy"
		}
		if healthy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// syncFunction keeps Alexandria's owner/scope checks, including oldDoc on
// deletion, so seeded documents carry the channels Floox imports from.
const syncFunction = `function(doc,oldDoc){
var user=doc.user||(oldDoc&&oldDoc.user);var scope=doc.dbId||(oldDoc&&oldDoc.dbId);
if(typeof user!=="string"||!/^[A-Za-z0-9_-]{1,128}$/.test(user)||(oldDoc&&oldDoc.user&&oldDoc.user!==user)||typeof scope!=="string"||scope.indexOf(user+"-")!==0){throw({forbidden:"outside native library"});}
requireAccess(user);channel([user,scope]);}`

// Setup creates the Gateway database of the disposable stack.
func Setup(ctx context.Context, c Config) error {
	var exists bool
	var names []string
	if err := request(ctx, c.AdminURL, c.Username, c.Password, "GET", "/_all_dbs", nil, &names); err != nil {
		return err
	}
	for _, name := range names {
		exists = exists || name == c.Database
	}
	path := "/"
	if exists {
		path = "/_config"
	}
	return c.gateway(ctx, "PUT", path, map[string]any{
		"bucket": c.Database, "use_views": true, "num_index_replicas": 0,
		"enable_shared_bucket_access": true, "guest": map[string]bool{"disabled": true},
		"sync": syncFunction,
	}, nil)
}

// CreateSession creates or updates the principal with exactly these channels
// and returns a 24-hour SyncGatewaySession cookie value for it.
func CreateSession(ctx context.Context, c Config, user string, channels []string) (string, error) {
	if err := c.gateway(ctx, "PUT", "/_user/"+url.PathEscape(user), map[string]any{
		"name": user, "password": rand.Text(), "admin_channels": channels,
	}, nil); err != nil {
		return "", err
	}
	var grant struct {
		SessionID string `json:"session_id"`
	}
	if err := c.gateway(ctx, "POST", "/_session", map[string]any{"name": user, "ttl": 86400}, &grant); err != nil {
		return "", err
	}
	if grant.SessionID == "" {
		return "", errors.New("empty gateway session")
	}
	return grant.SessionID, nil
}
