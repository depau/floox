package store

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/kosync"
)

func TestProgressPushedToKosyncAfterDebounce(t *testing.T) {
	progressDelay = 100 * time.Millisecond
	t.Cleanup(func() { progressDelay = 30 * time.Second })
	type push struct {
		header http.Header
		body   map[string]any
	}
	pushes := make(chan push, 10)
	ko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		pushes <- push{r.Header.Clone(), body}
		_ = json.NewEncoder(w).Encode(map[string]any{"document": body["document"], "timestamp": 1})
	}))
	t.Cleanup(ko.Close)
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, url.Values{"kosync_enabled": {"on"}, "kosync_url": {ko.URL}, "kosync_username": {"reader-ko"}, "kosync_password": {"ko-secret"}})
	if _, err := h.store.DB.Exec(`INSERT INTO devices (id, user_id, name, account, login_hash, companion_hash, created_at, last_seen_at) VALUES ('dev1', ?, 'Note Air', 'acct', 'x', 'x', 1, 1)`, h.userID); err != nil {
		t.Fatal(err)
	}
	h.do("GET", "/store?fragment=1", nil, h.cookie)
	b, err := h.store.Add(context.Background(), h.userID, entryID(src.ID, "urn:walden"), 0)
	if err != nil {
		t.Fatal(err)
	}
	var key, raw string
	if err = h.store.DB.QueryRow("SELECT doc_id, body FROM docs WHERE user_id = ? AND doc_id LIKE ?", h.userID, "%#"+b.DocID).Scan(&key, &raw); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	for i, progress := range []string{"10/100", "30/100", "50/100"} {
		body["progress"] = progress
		next, _ := json.Marshal(body)
		if err = h.journal.Ingest(context.Background(), h.userID, journal.Doc{DocID: key, Rev: fmt.Sprintf("%d-k", i+9), Body: next}); err != nil {
			t.Fatal(err)
		}
	}
	var got push
	select {
	case got = <-pushes:
	case <-time.After(5 * time.Second):
		t.Fatal("no kosync push")
	}
	select {
	case extra := <-pushes:
		t.Fatalf("debounce sent a second push: %v", extra.body)
	case <-time.After(300 * time.Millisecond):
	}
	md5sum := md5.Sum([]byte("ko-secret"))
	partial, _ := kosync.PartialMD5(bytes.NewReader(c.book), int64(len(c.book)))
	if got.header.Get("x-auth-user") != "reader-ko" || got.header.Get("x-auth-key") != hex.EncodeToString(md5sum[:]) || got.header.Get("Accept") != kosync.Accept {
		t.Fatalf("headers = %v", got.header)
	}
	if got.body["document"] != partial || got.body["percentage"] != 0.5 || got.body["progress"] != "50" || got.body["device"] != "Floox" || got.body["device_id"] != "dev1" {
		t.Fatalf("body = %v", got.body)
	}
}

func TestProgressAfterTheFileChanged(t *testing.T) {
	progressDelay = 10 * time.Millisecond
	t.Cleanup(func() { progressDelay = 30 * time.Second })
	changed := bytes.Repeat([]byte("edited metadata "), 500)
	want, _ := kosync.PartialMD5(bytes.NewReader(changed), int64(len(changed)))
	accepted := make(chan string, 1)
	ko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["document"] != want {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{}`))
		accepted <- want
	}))
	t.Cleanup(ko.Close)
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, url.Values{"kosync_enabled": {"on"}, "kosync_url": {ko.URL}, "kosync_username": {"reader-ko"}, "kosync_password": {"ko-secret"}})
	h.do("GET", "/store?fragment=1", nil, h.cookie)
	b, err := h.store.Add(context.Background(), h.userID, entryID(src.ID, "urn:walden"), 0)
	if err != nil {
		t.Fatal(err)
	}
	c.book = changed
	var key, raw string
	if err = h.store.DB.QueryRow("SELECT doc_id, body FROM docs WHERE user_id = ? AND doc_id LIKE ?", h.userID, "%#"+b.DocID).Scan(&key, &raw); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	body["progress"] = "50/100"
	next, _ := json.Marshal(body)
	if err = h.journal.Ingest(context.Background(), h.userID, journal.Doc{DocID: key, Rev: "9-k", Body: next}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("progress was not sent with the file's new hash")
	}
}

func TestProgressInAPDFIsThePage(t *testing.T) {
	progressDelay = 10 * time.Millisecond
	t.Cleanup(func() { progressDelay = 30 * time.Second })
	pushes := make(chan map[string]any, 2)
	ko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		pushes <- body
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ko.Close)
	h := setup(t)
	c := newCatalog(t)
	src := h.addSource(c, url.Values{"kosync_enabled": {"on"}, "kosync_url": {ko.URL}, "kosync_username": {"reader-ko"}, "kosync_password": {"ko-secret"}})
	h.do("GET", "/store?fragment=1", nil, h.cookie)
	b, err := h.store.Add(context.Background(), h.userID, entryID(src.ID, "urn:walden"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.DB.Exec("UPDATE external_books SET format = 'PDF' WHERE id = ?", b.ID); err != nil {
		t.Fatal(err)
	}
	var key, raw string
	if err = h.store.DB.QueryRow("SELECT doc_id, body FROM docs WHERE user_id = ? AND doc_id LIKE ?", h.userID, "%#"+b.DocID).Scan(&key, &raw); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	for i, step := range []struct {
		status, page string
		percentage   float64
	}{{"1", "50", 0.25}, {"2", "200", 1}} {
		body["progress"], body["readingStatus"] = "50/200", step.status
		next, _ := json.Marshal(body)
		if err = h.journal.Ingest(context.Background(), h.userID, journal.Doc{DocID: key, Rev: fmt.Sprintf("%d-k", i+9), Body: next}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-pushes:
			if got["progress"] != step.page || got["percentage"] != step.percentage {
				t.Fatalf("sent %v, want page %s", got, step.page)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no kosync push")
		}
	}
}
