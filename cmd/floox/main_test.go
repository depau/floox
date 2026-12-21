package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserCLI(t *testing.T) {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "FLOOX_") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("FLOOX_DATA_DIR", t.TempDir())
	t.Setenv("FLOOX_PUBLIC_URL", "http://floox.example")
	t.Setenv("FLOOX_OIDC_ISSUER", "http://identity.example")
	t.Setenv("FLOOX_OIDC_CLIENT_ID", "floox")
	t.Setenv("FLOOX_OIDC_CLIENT_SECRET", "synthetic")
	if err := run([]string{"user", "add", "--email", "alice@example.test", "--name", "Alice", "--admin"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"user", "list"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"user"}, {"user", "invalid"}, {"invalid"}, {"user", "add", "--email", "invalid", "--name", "Name"}, {"user", "add", "--email", "alice@example.test", "--name", "Duplicate"}, {"user", "add", "--password-stdin"}, {"user", "set-password", "--email", "alice@example.test", "--password-stdin"}} {
		if err := run(args); err == nil {
			t.Fatalf("invalid invocation accepted: %v", args)
		}
	}
}
func TestHealthcheck(t *testing.T) {
	status := 200
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Error("wrong health path")
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	t.Setenv("FLOOX_LISTEN", strings.TrimPrefix(server.URL, "http://"))
	if err := run([]string{"healthcheck"}); err != nil {
		t.Fatal(err)
	}
	status = 503
	if err := healthcheck(); err == nil {
		t.Fatal("unhealthy service accepted")
	}
}
func TestPasswordStdin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(" spaces stay \r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	previous := os.Stdin
	os.Stdin = file
	t.Cleanup(func() { os.Stdin = previous })
	password, err := readPassword()
	if err != nil || password != " spaces stay " {
		t.Fatalf("password whitespace changed: %q %v", password, err)
	}
}
