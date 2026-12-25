//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"github.com/depau/floox/internal/auth"
	"golang.org/x/net/html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogin(t *testing.T) {
	base := os.Getenv("FLOOX_E2E_URL")
	email := os.Getenv("FLOOX_E2E_EMAIL")
	password := os.Getenv("FLOOX_E2E_PASSWORD")
	grpcAddress := os.Getenv("FLOOX_E2E_DEX_GRPC_ADDR")
	if base == "" {
		base = "http://127.0.0.1:18081"
		email = "alice@floox.test"
		password = "synthetic-alice-password"
		grpcAddress = "127.0.0.1:15557"
		compose := startCompose(t, base)
		compose("", "exec", "-T", "floox", "floox", "user", "list")
		noShell(t, "floox-e2e-floox-1")
		noShell(t, "floox-e2e-dex-1")
		compose(password+"\n", "exec", "-T", "floox", "floox", "user", "add", "--email", email, "--name", "Alice Reader", "--password-stdin")
		compose(password+"\n", "exec", "-T", "floox", "floox", "user", "set-password", "--email", email, "--password-stdin")
		compose("synthetic-bootstrap-password\n", "exec", "-T", "floox", "floox", "user", "set-password", "--email", "bootstrap@floox.test", "--password-stdin")
		response := login(t, base, "bootstrap@floox.test", "synthetic-bootstrap-password")
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("bootstrap login HTTP %d", response.StatusCode)
		}
	} else if email == "" || password == "" {
		t.Fatal("FLOOX_E2E_EMAIL and FLOOX_E2E_PASSWORD are required with FLOOX_E2E_URL")
	}
	t.Run("allowed user", func(t *testing.T) {
		response := login(t, base, email, password)
		defer response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("signed-in landing HTTP %d", response.StatusCode)
		}
		if response.Request.URL.Path == "/login" || strings.HasPrefix(response.Request.URL.Path, "/dex/") {
			t.Fatalf("did not reach signed-in landing: %s", response.Request.URL.Path)
		}
	})
	t.Run("dex user not allowed", func(t *testing.T) {
		if grpcAddress == "" {
			t.Skip("FLOOX_E2E_DEX_GRPC_ADDR not supplied for existing instance")
		}
		dex, err := auth.NewDex(grpcAddress)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { dex.Close() })
		ghost := &auth.User{ID: "synthetic-unknown-user", Email: "unlisted@floox.test", Name: "Unlisted Reader"}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = dex.CreatePassword(ctx, ghost, "synthetic-ghost-password"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := dex.DeletePassword(ctx, ghost.Email); err != nil {
				t.Error(err)
			}
		})
		if err = dex.VerifyPassword(ctx, ghost.Email, "synthetic-ghost-password"); err != nil {
			t.Fatal(err)
		}
		if err = dex.UpdatePassword(ctx, ghost.Email, "Renamed Reader", "replacement-ghost-password"); err != nil {
			t.Fatal(err)
		}
		if err = dex.VerifyPassword(ctx, ghost.Email, "synthetic-ghost-password"); err == nil {
			t.Fatal("dex accepted replaced password")
		}
		response := login(t, base, ghost.Email, "replacement-ghost-password")
		defer response.Body.Close()
		if response.StatusCode != 403 {
			t.Fatalf("unlisted user HTTP %d, want 403", response.StatusCode)
		}
	})
}

func startCompose(t *testing.T, base string) func(string, ...string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(t.TempDir(), "ports.yml")
	if err = os.WriteFile(override, []byte("services:\n  dex:\n    ports:\n      - '127.0.0.1:15557:5557'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"compose", "-p", "floox-e2e", "-f", filepath.Join(root, "deploy/compose/compose.yml"), "-f", override}
	environment := append(os.Environ(), "FLOOX_PUBLIC_URL="+base, "FLOOX_BIND=127.0.0.1:18081", "FLOOX_OIDC_CLIENT_SECRET="+auth.RandomToken(), "FLOOX_BOOTSTRAP_ADMIN_EMAIL=bootstrap@floox.test")
	command := func(input string, more ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", append(append([]string{}, args...), more...)...)
		cmd.Env = environment
		cmd.Stdin = strings.NewReader(input)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compose %s: %v\n%s", more[0], err, output)
		}
	}
	t.Cleanup(func() { command("", "down", "--volumes", "--remove-orphans") })
	command("", "up", "-d", "--build", "--wait", "--wait-timeout", "90")
	return command
}

func login(t *testing.T, base, email, password string) *http.Response {
	t.Helper()
	_, response := signIn(t, base, email, password)
	return response
}

func signIn(t *testing.T, base, email, password string) (*http.Client, *http.Response) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	response, err := client.Get(strings.TrimRight(base, "/") + "/auth/start")
	if err != nil {
		t.Fatal(err)
	}
	document, err := html.Parse(io.LimitReader(response.Body, 2<<20))
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var form *html.Node
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "form" {
			form = node
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(document)
	if form == nil {
		t.Fatalf("dex login form missing: HTTP %d at %s", response.StatusCode, response.Request.URL.Path)
	}
	values := url.Values{}
	action := ""
	for _, attribute := range form.Attr {
		if attribute.Key == "action" {
			action = attribute.Val
		}
	}
	var inputs func(*html.Node)
	inputs = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "input" {
			attributes := map[string]string{}
			for _, a := range node.Attr {
				attributes[a.Key] = a.Val
			}
			name := attributes["name"]
			if name != "" {
				values.Set(name, attributes["value"])
			}
			if attributes["type"] == "password" {
				values.Set(name, password)
			}
			if attributes["type"] == "email" || name == "login" {
				values.Set(name, email)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			inputs(child)
		}
	}
	inputs(form)
	endpoint, err := response.Request.URL.Parse(action)
	if err != nil {
		t.Fatal(err)
	}
	response, err = client.PostForm(endpoint.String(), values)
	if err != nil {
		t.Fatal(fmt.Errorf("post dex login: %w", err))
	}
	return client, response
}
