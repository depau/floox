package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func testConfig(admin string) Config {
	return Config{AdminURL: admin, Username: "admin", Password: "synthetic-password", Database: "neocloud"}
}
func reply(w http.ResponseWriter, body any) { _ = json.NewEncoder(w).Encode(body) }
func readBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error(err)
	}
	return body
}

func TestSetupOwnershipAndAbsence(t *testing.T) {
	for _, tc := range []struct {
		name, sync        string
		status            int
		listed, wantError bool
		put               string
	}{
		{"create404", "", 404, false, false, "/neocloud/"},
		{"create403", "", 403, false, false, "/neocloud/"},
		{"deniedExisting", "", 403, true, true, ""},
		{"deniedAuth", "", 401, false, true, ""},
		{"foreign", "function(doc){}", 200, true, true, ""},
		{"markerPrefixNotOwned", SyncFunction(Marker("neocloud-other")), 200, true, true, ""},
		{"updateOwned", SyncFunction(Marker("neocloud")), 200, true, false, "/neocloud/_config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			put := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, p, _ := r.BasicAuth()
				if u != "admin" || p != "synthetic-password" {
					t.Error("missing basic auth")
				}
				switch {
				case r.Method == "PUT":
					put = r.URL.Path
					body := readBody(t, r)
					if body["bucket"] != "neocloud" || body["use_views"] != true || body["enable_shared_bucket_access"] != true {
						t.Error("incorrect bucket configuration")
					}
					if body["guest"].(map[string]any)["disabled"] != true {
						t.Error("guest not disabled")
					}
					if body["sync"] != SyncFunction(Marker("neocloud")) {
						t.Error("incorrect sync function")
					}
				case r.URL.Path == "/neocloud/_config":
					w.WriteHeader(tc.status)
					if tc.status == 200 {
						reply(w, map[string]string{"sync": tc.sync})
					}
				case r.URL.Path == "/_all_dbs":
					if tc.listed {
						reply(w, []string{"neocloud"})
					} else {
						reply(w, []string{})
					}
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			err := Setup(context.Background(), testConfig(srv.URL))
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v", err)
			}
			if put != tc.put {
				t.Fatalf("PUT %q, want %q", put, tc.put)
			}
		})
	}
}

func TestUserGrantsAndPassword(t *testing.T) {
	exists := false
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/neocloud/_user/ps_device" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Method == "GET" {
			if !exists {
				w.WriteHeader(404)
			}
			return
		}
		body = readBody(t, r)
		exists = true
	}))
	defer srv.Close()
	ctx, c := context.Background(), testConfig(srv.URL)
	if err := EnsureUser(ctx, c, "ps_device", []string{"uidA"}, "", false); err != nil {
		t.Fatal(err)
	}
	if body["password"] == "" {
		t.Fatal("new user has no generated password")
	}
	if !reflect.DeepEqual(body["admin_channels"], []any{"uidA"}) {
		t.Fatalf("excess grants: %v", body)
	}
	if err := EnsureUser(ctx, c, "ps_device", []string{"uidA", "uidA-NOTE_TREE"}, "ignored", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["password"]; ok {
		t.Fatal("implicitly rotated password")
	}
	if !reflect.DeepEqual(body["admin_channels"], []any{"uidA", "uidA-NOTE_TREE"}) {
		t.Fatalf("grants = %v", body)
	}
	if err := EnsureUser(ctx, c, "ps_device", nil, "new-password", true); err != nil {
		t.Fatal(err)
	}
	if body["password"] != "new-password" || len(body["admin_channels"].([]any)) != 0 || len(body["admin_roles"].([]any)) != 0 {
		t.Fatalf("rotation/revocation = %v", body)
	}
}

func TestSessions(t *testing.T) {
	for _, tc := range []struct {
		name, cookie, id string
		expires          time.Time
		wantError        bool
	}{
		{"valid", "SyncGatewaySession", "synthetic-session", time.Now().Add(time.Hour), false},
		{"wrongCookie", "other", "session", time.Now().Add(time.Hour), true},
		{"emptyID", "SyncGatewaySession", "", time.Now().Add(time.Hour), true},
		{"expired", "SyncGatewaySession", "session", time.Now().Add(-time.Hour), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deleted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" {
					deleted = r.URL.Path == "/neocloud/_session/synthetic-session"
					return
				}
				body := readBody(t, r)
				if body["name"] != "ps_device" || body["ttl"] != float64(3600) {
					t.Errorf("session body %v", body)
				}
				reply(w, map[string]any{"cookie_name": tc.cookie, "session_id": tc.id, "expires": tc.expires})
			}))
			defer srv.Close()
			c := testConfig(srv.URL)
			id, err := CreateSession(context.Background(), c, "ps_device", time.Hour)
			if (err != nil) != tc.wantError {
				t.Fatalf("session = %q, %v", id, err)
			}
			if !tc.wantError {
				if err := DeleteSession(context.Background(), c, id); err != nil {
					t.Fatal(err)
				}
				if !deleted {
					t.Fatal("wrong deletion target")
				}
			}
		})
	}
}

func TestCouchbaseSetupIdempotent(t *testing.T) {
	initialized, bucket := false, false
	initCalls, bucketCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pools":
			if initialized {
				reply(w, map[string]any{"pools": []any{map[string]string{"name": "default"}}})
			} else {
				reply(w, map[string]any{"pools": []any{}})
			}
		case "/clusterInit":
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Error("clusterInit must be form encoded")
			}
			_ = r.ParseForm()
			if r.Form.Get("username") != "admin" || r.Form.Get("services") != "kv" {
				t.Error("invalid cluster parameters")
			}
			if r.Form.Get("hostname") != "" {
				t.Error("must not advertise host-side loopback")
			}
			initialized = true
			initCalls++
		case "/pools/default/buckets":
			_ = r.ParseForm()
			if r.Form.Get("name") != "neocloud" || r.Form.Get("replicaNumber") != "0" {
				t.Error("invalid bucket parameters")
			}
			bucket = true
			bucketCalls++
			w.WriteHeader(202)
		case "/pools/default/buckets/neocloud":
			if !bucket {
				w.WriteHeader(404)
				return
			}
			reply(w, map[string]any{"nodes": []any{map[string]string{"status": "healthy"}}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := testConfig(srv.URL)
	c.CouchbaseURL = srv.URL
	for range 2 {
		if err := SetupCouchbase(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	if initCalls != 1 || bucketCalls != 1 {
		t.Fatalf("non-idempotent: init %d bucket %d", initCalls, bucketCalls)
	}
}

func TestRejectedCredentialsNeverInitializeCluster(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("must not mutate inaccessible cluster")
		}
		w.WriteHeader(401)
	}))
	defer srv.Close()
	c := testConfig(srv.URL)
	c.CouchbaseURL = srv.URL
	var status UpstreamError
	if err := SetupCouchbase(context.Background(), c); !errors.As(err, &status) || status.Status != 401 {
		t.Fatalf("error = %v", err)
	}
}

func TestValidation(t *testing.T) {
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Database = "a/b" }, func(c *Config) { c.Database = "a%2fb" },
		func(c *Config) { c.AdminURL = "" }, func(c *Config) { c.AdminURL = "http://user@host" },
		func(c *Config) { c.AdminURL = "http://host/path" }, func(c *Config) { c.Password = "" },
	} {
		c := testConfig("http://localhost:4985")
		mutate(&c)
		if c.Validate() == nil {
			t.Fatal("invalid config accepted")
		}
	}
	if err := testConfig("http://localhost:4985").Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestClientDatabaseScopeAndOpaqueNumbers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/neocloud/_changes" || r.URL.Query().Get("since") != "5" {
			t.Errorf("incorrect request target: %s", r.URL)
		}
		if r.Method == "POST" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{"opaque":9007199254740993}`))
	}))
	defer srv.Close()
	client := New(testConfig(srv.URL))
	var body map[string]any
	if err := client.Request(context.Background(), "GET", "/_changes?since=5", nil, &body); err != nil {
		t.Fatal(err)
	}
	if body["opaque"] != json.Number("9007199254740993") {
		t.Fatalf("opaque integer lost precision: %v", body)
	}
	var status UpstreamError
	if err := client.Request(context.Background(), "POST", "/_changes?since=5", nil, nil); !errors.As(err, &status) || status.Status != 404 {
		t.Fatalf("lost upstream status: %v", err)
	}
}

func TestNoCredentialRedirect(t *testing.T) {
	visited := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { visited = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer source.Close()
	_, err := DatabaseExists(context.Background(), testConfig(source.URL))
	if err == nil || visited {
		t.Fatal("followed upstream credential redirect")
	}
}
