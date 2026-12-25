package kosync

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// gen returns the n-byte file whose byte at index i is (i*31 + (i>>8)) mod
// 256: the P(n) family from kosync-conformance SPEC.md §8.6.
func gen(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*31 + (i >> 8)) % 256)
	}
	return b
}

// goldenPartialMD5 is an independent implementation of KOReader's
// util.partialMD5, written from the Lua source and the SPEC.md §8.4 offset
// table, to avoid testing the package against itself. Offsets are 0 and
// 1024<<(2*i) for i = 0..10; the loop breaks at the first offset past EOF.
func goldenPartialMD5(t *testing.T, data []byte) string {
	t.Helper()
	offs := []int64{0}
	for i := 0; i <= 10; i++ {
		offs = append(offs, int64(1024)<<(2*i))
	}
	var buf bytes.Buffer
	for _, o := range offs {
		if o >= int64(len(data)) {
			break
		}
		end := o + 1024
		if end > int64(len(data)) {
			end = int64(len(data))
		}
		buf.Write(data[o:end])
	}
	sum := md5.Sum(buf.Bytes())
	return hex.EncodeToString(sum[:])
}

func TestPartialMD5GoldenVectors(t *testing.T) {
	// Pinned digests from kosync-conformance SPEC.md §8.6, all double-checked
	// against a separate Python implementation of the same rule.
	vectors := []struct {
		size int
		want string
	}{
		{500, "21f0df72cce9bc7da8dae2512ee5feed"},
		{1024, "f4cd1641040a17288bb6104d9e66bdb5"},
		{1025, "170a888db01c00d8fc3e5d8d84de5838"},
		{2048, "d0e59a0c7b893c3b8d6a9bddbd64e631"},
		// 3000 shares the P(2048) digest: only size decides the sample
		// count, and the sample windows agree.
		{3000, "d0e59a0c7b893c3b8d6a9bddbd64e631"},
		{200000, "1784b150454ef4cf6780ceb94af0386f"},
		{1050000, "0fca5c751677ecbc2dcfe80ea75ace32"},
	}
	for _, v := range vectors {
		data := gen(v.size)
		got, err := PartialMD5(bytes.NewReader(data), int64(v.size))
		if err != nil {
			t.Fatalf("P(%d): %v", v.size, err)
		}
		if got != v.want {
			t.Errorf("P(%d): got %s, want %s (independent impl says %s)",
				v.size, got, v.want, goldenPartialMD5(t, data))
		}
	}
}

func TestPartialMD5FirstOffsetIsZero(t *testing.T) {
	// KOReader's i = -1 term overflows LuaJIT's 32-bit shift to 0, so the
	// first sample starts at offset 0. A 1024-byte file hashes exactly its
	// own bytes; an implementation that starts at 256 would differ.
	data := gen(1024)
	got, err := PartialMD5(bytes.NewReader(data), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got != goldenPartialMD5(t, data) {
		t.Errorf("first offset drift: got %s, want %s", got, goldenPartialMD5(t, data))
	}
}

func TestPartialMD5StopsAtEOF(t *testing.T) {
	// 1025 bytes: two samples (offsets 0 and 1024), the second 1 byte long
	// and truncated, not padded.
	data := gen(1025)
	got, err := PartialMD5(bytes.NewReader(data), 1025)
	if err != nil {
		t.Fatal(err)
	}
	if got != "170a888db01c00d8fc3e5d8d84de5838" {
		t.Errorf("got %s, want the pinned P(1025) digest", got)
	}
}

func TestPartialMD5EmptyFile(t *testing.T) {
	got, err := PartialMD5(bytes.NewReader(nil), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != "d41d8cd98f00b204e9800998ecf8427e" {
		t.Errorf("empty file: got %s, want the md5 of the empty string", got)
	}
}

// The server the httptest cases talk to, recording what it saw.
type recordingServer struct {
	lastRequest *http.Request
	lastBody    []byte
	status      int
}

func newKosyncServer(t *testing.T, rs *recordingServer, check func(*testing.T, *http.Request, []byte) (int, string)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.lastRequest = r
		body, _ := io.ReadAll(r.Body)
		rs.lastBody = body
		status, resp := check(t, r, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(resp))
	}))
}

func TestPushHeadersAndBody(t *testing.T) {
	rs := &recordingServer{}
	srv := newKosyncServer(t, rs, func(t *testing.T, r *http.Request, body []byte) (int, string) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s, want PUT", r.Method)
		}
		if r.URL.Path != "/syncs/progress" {
			t.Errorf("path = %s, want /syncs/progress", r.URL.Path)
		}
		if got := r.Header.Get("Accept"); got != Accept {
			t.Errorf("Accept = %q, want %q", got, Accept)
		}
		if got := r.Header.Get("x-auth-user"); got != "alice" {
			t.Errorf("x-auth-user = %q", got)
		}
		// x-auth-key is the md5 hex of the password, not the password.
		if got := r.Header.Get("x-auth-key"); got != AuthKey("hunter2") {
			t.Errorf("x-auth-key = %q, want %q", got, AuthKey("hunter2"))
		}
		var in map[string]any
		if err := json.Unmarshal(body, &in); err != nil {
			t.Fatalf("bad json: %v", err)
		}
		for key, want := range map[string]any{
			"document":   "59d481d168cca6267322f150c5f6a2a3",
			"progress":   "/body/DocFragment[11]/body/div/p[7]/text().123",
			"percentage": 0.4213,
			"device":     "Floox",
			"device_id":  "dev-1",
		} {
			if got := in[key]; got != want {
				t.Errorf("body.%s = %v, want %v", key, got, want)
			}
		}
		return 200, `{"document":"59d481d168cca6267322f150c5f6a2a3","timestamp":1790005119}`
	})
	defer srv.Close()

	c := New(srv.URL, "alice", "hunter2")
	ts, err := c.Push(context.Background(), Progress{
		Document:   "59d481d168cca6267322f150c5f6a2a3",
		Progress:   "/body/DocFragment[11]/body/div/p[7]/text().123",
		Percentage: 0.4213,
		Device:     "Floox",
		DeviceID:   "dev-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ts != 1790005119 {
		t.Errorf("timestamp = %d", ts)
	}
}

func TestPushOmitsEmptyDeviceID(t *testing.T) {
	srv := newKosyncServer(t, &recordingServer{}, func(t *testing.T, r *http.Request, body []byte) (int, string) {
		if strings.Contains(string(body), "device_id") {
			t.Errorf("device_id emitted for an empty id: %s", body)
		}
		return 200, `{"document":"d","timestamp":1}`
	})
	defer srv.Close()

	c := New(srv.URL, "u", "p")
	if _, err := c.Push(context.Background(), Progress{Document: "d", Progress: "5", Percentage: 0.5, Device: "Floox"}); err != nil {
		t.Fatal(err)
	}
}

func TestPushAnswerWithoutDocument(t *testing.T) {
	answer := `{"status":"progress updated"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) }))
	defer srv.Close()
	c := New(srv.URL, "u", "p")
	p := Progress{Document: "d", Progress: "5", Percentage: 0.05, Device: "Floox"}
	if _, err := c.Push(context.Background(), p); err != nil {
		t.Fatalf("Grimmory's answer refused: %v", err)
	}
	answer = `{"document":"other","timestamp":1}`
	if _, err := c.Push(context.Background(), p); err == nil {
		t.Fatal("an answer about another document was accepted")
	}
}

func TestPushServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer srv.Close()
	c := New(srv.URL, "u", "p")
	if _, err := c.Push(context.Background(), Progress{Document: "d", Progress: "1", Percentage: 0, Device: "Floox"}); err == nil {
		t.Fatal("expected an error for a 500 response")
	}
}

func TestAuthorize(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/users/auth" && !strings.HasPrefix(r.URL.Path, "/syncs/progress/") {
				t.Errorf("got %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("x-auth-user") != "alice" || r.Header.Get("x-auth-key") != AuthKey("pw") {
				t.Errorf("missing auth headers")
			}
			w.Write([]byte(`{"authorized":"OK"}`))
		}))
		defer srv.Close()
		if err := New(srv.URL, "alice", "pw").Authorize(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			w.Write([]byte(`{"message":"Unauthorized","code":2001}`))
		}))
		defer srv.Close()
		err := New(srv.URL, "alice", "wrong").Authorize(context.Background())
		var ue *UnauthorizedError
		if !errors.As(err, &ue) {
			t.Fatalf("got %v, want UnauthorizedError", err)
		}
	})
	for name, answer := range map[string]http.HandlerFunc{
		"web app": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<!doctype html>")) },
		"sync turned off": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/users/auth" {
				w.WriteHeader(401)
			}
			w.Write([]byte(`{"username":"alice"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(answer)
			defer srv.Close()
			var ue *UnauthorizedError
			if err := New(srv.URL, "alice", "pw").Authorize(context.Background()); !errors.As(err, &ue) {
				t.Fatalf("got %v, want UnauthorizedError", err)
			}
		})
	}
}

func TestAuthKeyMatchesKOReader(t *testing.T) {
	// KOReader's plugin hashes the password with md5 before sending it; the
	// reference server stores that digest. Lowercase hex, 32 characters.
	if got := AuthKey("hunter2"); got != "2ab96390c7dbe3439de74d0c9b0b1767" {
		t.Errorf("AuthKey = %q", got)
	}
}

func TestParseServerURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://sync.example.com", "https://sync.example.com"},
		{"http://127.0.0.1:7200/", "http://127.0.0.1:7200/"},
	} {
		got, err := ParseServerURL(tc.in)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, in := range []string{"", "example.com", "ftp://x"} {
		if _, err := ParseServerURL(in); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

func TestBaseURLTrailingSlash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "//") {
			t.Errorf("path = %q, want a single slash", r.URL.Path)
		}
		w.Write([]byte(`{"authorized":"OK"}`))
	}))
	defer srv.Close()
	c := New(srv.URL+"/", "u", "p")
	if err := c.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
}
