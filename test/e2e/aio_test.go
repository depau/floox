//go:build e2e

package e2e

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, output)
	}
	return strings.TrimSpace(string(output))
}

// noShell fails when the container's image holds a shell.
func noShell(t *testing.T, container string) {
	t.Helper()
	cmd := exec.Command("docker", "export", container)
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	files := 0
	for archive := tar.NewReader(output); ; files++ {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if slices.Contains([]string{"sh", "ash", "bash", "dash", "busybox"}, path.Base(header.Name)) {
			t.Errorf("%s has a shell: %s", container, header.Name)
		}
	}
	if err = cmd.Wait(); err != nil || files == 0 {
		t.Fatalf("export %s: %d files, %v", container, files, err)
	}
}

func TestAllInOne(t *testing.T) {
	const (
		name     = "floox-aio-e2e" // container, volume and image
		base     = "http://127.0.0.1:18120"
		email    = "owner@floox.test"
		password = "synthetic-owner-password"
		changed  = "synthetic-changed-password"
		member   = "member@floox.test"
	)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	clean := func() {
		exec.Command("docker", "rm", "-f", name).Run()
		exec.Command("docker", "volume", "rm", name).Run()
	}
	clean()
	t.Cleanup(clean)
	docker(t, "build", "--target", "aio", "-t", name, root)
	docker(t, "run", "-d", "--name", name, "-p", "127.0.0.1:18120:8080", "-v", name+":/var/lib/floox",
		"--read-only", "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "FLOOX_PUBLIC_URL="+base, "-e", "FLOOX_BOOTSTRAP_ADMIN_EMAIL="+email, "-e", "FLOOX_BOOTSTRAP_ADMIN_PASSWORD="+password, name)
	ready := func() {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if response, err := http.Get(base + "/healthz"); err == nil {
				response.Body.Close()
				if response.StatusCode == 200 {
					return
				}
			}
		}
		t.Fatalf("not ready:\n%s", docker(t, "logs", name))
	}
	// expect signs in and checks whether that ends on a Floox page.
	expect := func(email, password string, allowed bool) *http.Client {
		t.Helper()
		client, response := signIn(t, base, email, password)
		response.Body.Close()
		at := response.Request.URL.Path
		if in := response.StatusCode == 200 && at != "/login" && !strings.HasPrefix(at, "/dex/"); in != allowed {
			t.Fatalf("%s signed in: %t, want %t (HTTP %d at %s)", email, in, allowed, response.StatusCode, at)
		}
		return client
	}
	post := func(client *http.Client, page string, form url.Values) {
		t.Helper()
		response, err := client.Get(base + page)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(body)
		if csrf == nil {
			t.Fatalf("no form on %s: HTTP %d", page, response.StatusCode)
		}
		form.Set("csrf", string(csrf[1]))
		if response, err = client.PostForm(base+page, form); err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("POST %s: HTTP %d", page, response.StatusCode)
		}
	}

	ready()
	noShell(t, name)
	expect(email, "synthetic-wrong-password", false)
	owner := expect(email, password, true)
	post(owner, "/settings/users", url.Values{"email": {member}, "name": {"Member"}, "password": {password}})
	post(owner, "/settings/account", url.Values{"name": {"Owner"}, "current_password": {password}, "password": {changed}, "confirm": {changed}})
	if users := docker(t, "exec", name, "floox", "user", "list"); !strings.Contains(users, member+"\tMember\tadmin=false") {
		t.Fatalf("floox user list: %s", users)
	}

	address := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	for port, open := range map[string]bool{"8080": true, "5556": false, "5557": false, "5558": false} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(address, port), 3*time.Second)
		if err == nil {
			conn.Close()
		}
		if (err == nil) != open {
			t.Errorf("port %s from outside the container: %v", port, err)
		}
	}

	started := time.Now()
	docker(t, "stop", name) // SIGTERM, and SIGKILL (exit code 137) after 10 s
	if code := docker(t, "wait", name); code != "0" || time.Since(started) > 8*time.Second {
		t.Fatalf("SIGTERM: exit code %s after %s", code, time.Since(started))
	}
	docker(t, "start", name) // with the first password still set
	ready()
	expect(email, password, false)
	expect(email, changed, true)
	expect(member, password, true)

	docker(t, "run", "--rm", "--pid", "container:"+name, "--user", "65532", "busybox:1.37", "killall", "-KILL", "dex")
	if code := docker(t, "wait", name); code != "1" {
		t.Fatalf("dex killed: exit code %s, want 1", code)
	}
	if logs := docker(t, "logs", "--tail", "5", name); !strings.Contains(logs, "dex exited: signal: killed") || strings.Contains(docker(t, "logs", name), password) {
		t.Fatalf("logs:\n%s", logs)
	}
}
