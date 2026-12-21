// Derived from Aragonite Alexandria Server internal/boox/{manage,config,session,channels}.go, Apache-2.0.
// Package gateway provisions Couchbase and the dedicated Sync Gateway database.
package gateway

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

// Client issues authenticated, database-scoped Gateway Admin API requests.
type Client struct{ config Config }

func New(c Config) *Client { return &Client{config: c} }

// EnsureUser grants exactly these channels without rotating existing credentials.
func (c *Client) EnsureUser(ctx context.Context, user string, channels []string) error {
	return EnsureUser(ctx, c.config, user, channels, "", false)
}

// CreateSession ensures the device principal's grants before issuing its private
// 24-hour backend session. The facade keeps this cookie behind its own handle.
func (c *Client) CreateSession(ctx context.Context, user string, channels []string) (string, error) {
	if err := c.EnsureUser(ctx, user, channels); err != nil {
		return "", err
	}
	return CreateSession(ctx, c.config, user, 24*time.Hour)
}

// Request accepts a database-relative path, including any query string. Callers
// must path-escape document IDs; a non-2xx response returns UpstreamError.
func (c *Client) Request(ctx context.Context, method, path string, body, out any) error {
	if err := c.config.Validate(); err != nil {
		return err
	}
	if !strings.HasPrefix(path, "/") {
		return errors.New("gateway request path must start with /")
	}
	return c.config.gateway(ctx, method, path, body, out)
}

type UpstreamError struct{ Status int }

func (e UpstreamError) Error() string { return fmt.Sprintf("gateway upstream status %d", e.Status) }

var httpClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func origin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

func (c Config) Validate() error {
	if c.Database == "" || strings.ContainsAny(c.Database, "/.?#\\%\r\n\t ") {
		return errors.New("invalid gateway database name")
	}
	if !origin(c.AdminURL) || (c.CouchbaseURL != "" && !origin(c.CouchbaseURL)) {
		return errors.New("invalid gateway or couchbase origin")
	}
	if c.Username == "" || c.Password == "" {
		return errors.New("gateway admin credentials required")
	}
	return nil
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
	const limit = 8 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if len(b) > limit {
		return errors.New("gateway reply exceeds limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	return decoder.Decode(out)
}

func (c Config) gateway(ctx context.Context, method, path string, body, out any) error {
	return request(ctx, c.AdminURL, c.Username, c.Password, method, "/"+c.Database+path, body, out)
}

// SetupCouchbase initializes an unconfigured single node and creates the
// dedicated bucket. It never resets an initialized cluster or existing bucket.
// Call this before starting Gateway, which needs the cluster at startup.
func SetupCouchbase(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.CouchbaseURL == "" {
		return errors.New("couchbase origin required")
	}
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

func Marker(database string) string { return "floox-library:" + database }

// SyncFunction retains Alexandria's owner/scope checks, including oldDoc on
// deletion. Client-supplied channel lists never grant access.
func SyncFunction(marker string) string {
	return fmt.Sprintf(`function(doc,oldDoc){ // %s
var user=doc.user||(oldDoc&&oldDoc.user);var scope=doc.dbId||(oldDoc&&oldDoc.dbId);
if(typeof user!=="string"||!/^[A-Za-z0-9_-]{1,128}$/.test(user)||(oldDoc&&oldDoc.user&&oldDoc.user!==user)||typeof scope!=="string"||scope.indexOf(user+"-")!==0){throw({forbidden:"outside native library"});}
requireAccess(user);channel([user,scope]);}`, marker)
}

// Setup provisions the optional Couchbase cluster, then creates or updates
// only a Gateway database bearing Floox's ownership marker. Runtime never calls it.
func Setup(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.CouchbaseURL != "" {
		if err := SetupCouchbase(ctx, c); err != nil {
			return err
		}
	}
	var existing struct {
		Sync string `json:"sync"`
	}
	err := c.gateway(ctx, "GET", "/_config", nil, &existing)
	path := "/_config"
	if err != nil {
		var status UpstreamError
		if !errors.As(err, &status) || (status.Status != 403 && status.Status != 404) {
			return err
		}
		// 3.2 can return 403 for absence. A server-level list distinguishes
		// absence from permission denial before any database write.
		exists, listErr := DatabaseExists(ctx, c)
		if listErr != nil {
			return listErr
		}
		if exists {
			return err
		}
		path = "/"
	} else if !strings.Contains(existing.Sync, "// "+Marker(c.Database)+"\n") {
		return errors.New("gateway database is not owned by Floox; use a dedicated database")
	}
	return c.gateway(ctx, "PUT", path, map[string]any{
		"bucket": c.Database, "use_views": true, "num_index_replicas": 0,
		"enable_shared_bucket_access": true, "guest": map[string]bool{"disabled": true},
		"session_cookie_secure": true, "session_cookie_http_only": true,
		"sync": SyncFunction(Marker(c.Database)),
	}, nil)
}

func DatabaseExists(ctx context.Context, c Config) (bool, error) {
	if err := c.Validate(); err != nil {
		return false, err
	}
	var names []string
	err := request(ctx, c.AdminURL, c.Username, c.Password, "GET", "/_all_dbs", nil, &names)
	for _, name := range names {
		if name == c.Database {
			return true, err
		}
	}
	return false, err
}

// EnsureUser replaces channel grants exactly. It does not grant the principal's
// own name as a channel: facade principals and BOOX owner UIDs differ. An omitted
// creation password is generated; existing passwords change only when requested.
func EnsureUser(ctx context.Context, c Config, name string, channels []string, password string, rotatePassword bool) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if name == "" {
		return errors.New("gateway user required")
	}
	path := "/_user/" + url.PathEscape(name)
	err := c.gateway(ctx, "GET", path, nil, nil)
	if err != nil {
		var status UpstreamError
		if !errors.As(err, &status) || status.Status != 404 {
			return err
		}
		if password == "" {
			password = rand.Text()
		}
	} else if !rotatePassword {
		password = ""
	}
	if channels == nil {
		channels = []string{}
	}
	body := map[string]any{"name": name, "disabled": false, "admin_channels": channels, "admin_roles": []string{}}
	if password != "" {
		body["password"] = password
	}
	return c.gateway(ctx, "PUT", path, body, nil)
}

func CreateSession(ctx context.Context, c Config, user string, ttl time.Duration) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	if user == "" || ttl < time.Second {
		return "", errors.New("gateway user and positive session ttl required")
	}
	var grant struct {
		CookieName string    `json:"cookie_name"`
		SessionID  string    `json:"session_id"`
		Expires    time.Time `json:"expires"`
	}
	if err := c.gateway(ctx, "POST", "/_session", map[string]any{"name": user, "ttl": int64(ttl / time.Second)}, &grant); err != nil {
		return "", err
	}
	if grant.CookieName != "SyncGatewaySession" || grant.SessionID == "" || !grant.Expires.After(time.Now()) {
		return "", errors.New("invalid gateway session reply")
	}
	return grant.SessionID, nil
}

func DeleteSession(ctx context.Context, c Config, sessionID string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if sessionID == "" {
		return errors.New("gateway session required")
	}
	return c.gateway(ctx, "DELETE", "/_session/"+url.PathEscape(sessionID), nil, nil)
}

func DeleteUser(ctx context.Context, c Config, user string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if user == "" {
		return errors.New("gateway user required")
	}
	return c.gateway(ctx, "DELETE", "/_user/"+url.PathEscape(user), nil, nil)
}
