//go:build e2e && sg

package sg_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/gateway"
)

// Owns only the disposable floox-sg-test compose project. It always tears the
// stack down, including on assertion/setup failures. No tablet is involved.
func TestCouchbaseLiteAttachmentAndUserIsolation(t *testing.T) {
	for _, tool := range []string{"docker", "java", "mvn"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("required tool %s: %v", tool, err)
		}
	}
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	env := append(os.Environ(),
		"FLOOX_TEST_SG_PROJECT=floox-sg-test", "FLOOX_TEST_SG_PASSWORD=flooxtestcb", "FLOOX_TEST_SG_DB=neocloud",
		"FLOOX_TEST_CB_PORT=18095", "FLOOX_TEST_SG_PUBLIC_PORT=14984", "FLOOX_TEST_SG_ADMIN_PORT=14985",
	)
	run := func(dir string, command string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Dir, cmd.Env = dir, env
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		cmd := exec.CommandContext(cleanupCtx, "docker", "compose", "-p", "floox-sg-test", "-f", "test/sg/compose.yml", "down", "-v", "--remove-orphans")
		cmd.Dir, cmd.Env = root, env
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("stack cleanup: %v\n%s", err, output)
		}
	})
	if output, err := run(root, "sh", "test/sg/up.sh"); err != nil {
		t.Fatalf("stack setup: %v\n%s", err, output)
	}
	c := gateway.Config{AdminURL: "http://127.0.0.1:14985", Username: "Administrator", Password: "flooxtestcb", Database: "neocloud", CouchbaseURL: "http://127.0.0.1:18095"}
	// Repeat the real setup to prove it is idempotent, not just against a fake.
	if err := gateway.Setup(ctx, c); err != nil {
		t.Fatal(err)
	}
	cookies := map[string]string{}
	client := gateway.New(c)
	for _, uid := range []string{"uidA", "uidB"} {
		cookie, err := client.CreateSession(ctx, "device-"+uid, []string{uid})
		if err != nil {
			t.Fatal(err)
		}
		cookies[uid] = cookie
	}
	clientDir := filepath.Join(root, "test/cbl")
	if output, err := run(clientDir, "sh", "prepare.sh"); err != nil {
		t.Fatalf("CBL dependencies: %v\n%s", err, output)
	}
	env = append(env, "LD_LIBRARY_PATH="+filepath.Join(clientDir, "target/native")+":"+os.Getenv("LD_LIBRARY_PATH"))
	temp := t.TempDir()
	cookieFiles := map[string]string{}
	for uid, cookie := range cookies {
		path := filepath.Join(temp, uid+".cookie")
		if err := os.WriteFile(path, []byte(cookie), 0600); err != nil {
			t.Fatal(err)
		}
		cookieFiles[uid] = "@" + path
	}
	java := func(command, uid, input, database string, options ...string) ([]byte, error) {
		args := []string{"-cp", "target/dependency/*", "Client.java", command, "ws://127.0.0.1:14984/neocloud", cookieFiles[uid], input, "--db", filepath.Join(temp, database)}
		return run(clientDir, "java", append(args, options...)...)
	}
	writeJSON := func(name string, body any) string {
		t.Helper()
		path := filepath.Join(temp, name)
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	attachment := []byte("synthetic page\x00\x01\xff\n")
	encoded := base64.StdEncoding.EncodeToString(attachment)
	note := map[string]any{"id": "synthetic-note", "body": map[string]any{"user": "uidA", "dbId": "uidA-NOTE_TREE", "title": "Synthetic notebook", "type": 1}, "attachments": map[string]any{"page": map[string]string{"content_type": "application/octet-stream", "data": encoded}}}
	input := writeJSON("push.json", []any{note})
	output, err := java("push", "uidA", input, "author", "--capture-subprotocol")
	if err != nil {
		t.Fatalf("A push: %v\n%s", err, output)
	}
	var protocol string
	for _, line := range strings.Split(string(output), "\n") {
		if strings.HasPrefix(strings.ToLower(line), "sec-websocket-protocol:") {
			protocol = line
		}
	}
	if protocol == "" {
		t.Fatalf("no real SDK subprotocol captured: %s", output)
	}
	t.Log(protocol)
	type document struct {
		ID          string         `json:"id"`
		Body        map[string]any `json:"body"`
		Attachments map[string]struct {
			ContentType string `json:"content_type"`
			Data        string `json:"data"`
		} `json:"attachments"`
	}
	pull := func(uid, database string) []document {
		t.Helper()
		out := filepath.Join(temp, uid+"-"+database+".json")
		if output, err := java("pull", uid, out, database, "--continuous-until-idle"); err != nil {
			t.Fatalf("%s pull: %v\n%s", uid, err, output)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var docs []document
		if err := json.Unmarshal(b, &docs); err != nil {
			t.Fatal(err)
		}
		return docs
	}
	docs := pull("uidA", "mirror")
	if len(docs) != 1 || docs[0].ID != "synthetic-note" || docs[0].Body["title"] != "Synthetic notebook" {
		t.Fatalf("A documents: %+v", docs)
	}
	decoded, err := base64.StdEncoding.DecodeString(docs[0].Attachments["page"].Data)
	if err != nil || !bytes.Equal(decoded, attachment) || docs[0].Attachments["page"].ContentType != "application/octet-stream" {
		t.Fatalf("attachment bytes or MIME type differ: %v", err)
	}
	if docs := pull("uidB", "isolated"); len(docs) != 0 {
		t.Fatalf("B saw A documents: %+v", docs)
	}
	// Read authorization must also hold on write: explicit owner fields do not
	// authorize B to publish into A's channel.
	// Use a new document ID: a known identical revision is a legitimate
	// no-op and need not execute the server's sync function.
	forbidden := writeJSON("forbidden.json", []any{map[string]any{"id": "forbidden-note", "body": note["body"]}})
	if output, err := java("push", "uidB", forbidden, "forbidden"); err == nil {
		t.Fatalf("cross-user push unexpectedly succeeded: %s", output)
	}
	// Persisted --db retains revision/checkpoint state. A second client edits
	// and deletes the pulled document; the first converges on both changes.
	note["body"].(map[string]any)["title"] = "Edited on second client"
	delete(note, "attachments")
	note["body"].(map[string]any)["_attachments"] = map[string]any{"page": map[string]string{"content_type": "application/octet-stream", "data": encoded}}
	input = writeJSON("edit.json", []any{note})
	if output, err := java("push", "uidA", input, "mirror"); err != nil {
		t.Fatalf("second client edit: %v\n%s", err, output)
	}
	docs = pull("uidA", "author")
	if len(docs) != 1 || docs[0].Body["title"] != "Edited on second client" {
		t.Fatalf("clients did not converge: %+v", docs)
	}
	input = writeJSON("delete.json", []any{map[string]any{"id": "synthetic-note", "delete": true}})
	if output, err := java("push", "uidA", input, "mirror"); err != nil {
		t.Fatalf("delete push: %v\n%s", err, output)
	}
	if docs := pull("uidA", "author"); len(docs) != 0 {
		t.Fatalf("deletion did not converge: %+v", docs)
	}
}
