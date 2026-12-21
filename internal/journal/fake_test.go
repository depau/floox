// Synthetic SG admin API fakes shared by journal tests. Derived from the
// Sync Gateway admin REST shapes, which Aragonite Alexandria Server's
// internal/boox/{journal,publication}.go exercise.
package journal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// fakeGateway is a minimal Sync Gateway admin API: a key-value document
// store with rev counters and a by-channel _changes feed filtered to one
// owner uid.
type fakeGateway struct {
	mu      sync.Mutex
	docs    map[string]*fakeDoc
	seq     int64
	history []fakeSeq // document writes in sequence order
}

type fakeDoc struct {
	id, rev string
	deleted bool
	body    map[string]any
}

type fakeSeq struct {
	seq  int64
	id   string
	rev  string
	drop bool
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{docs: map[string]*fakeDoc{}}
}

func (f *fakeGateway) Server() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/neocloud/_changes", f.changes)
	mux.HandleFunc("/neocloud/", f.doc)
	return httptest.NewServer(mux)
}

func (f *fakeGateway) changes(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	channels := query.Get("channels")
	since := int64(0)
	if s := query.Get("since"); s != "" {
		if parsed, err := strconv.ParseInt(s, 10, 64); err == nil {
			since = parsed
		} else {
			http.Error(w, "bad since", 400)
			return
		}
	}
	limit := 64
	if l := query.Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil {
			limit = parsed
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var results []map[string]any
	last := since
	for _, item := range f.history {
		if item.seq <= since {
			continue
		}
		doc, ok := f.docs[item.id]
		owner := ""
		if ok {
			owner, _ = doc.body["user"].(string)
		} else if !item.drop {
			continue
		}
		if channels != "" && owner != channels && !item.drop {
			// purge tombstones have no owner; include them, SG does too
			continue
		}
		if item.drop || doc == nil {
			results = append(results, map[string]any{"id": item.id, "deleted": true,
				"changes": []map[string]any{{"rev": item.rev}}})
		} else {
			results = append(results, map[string]any{"id": item.id,
				"changes": []map[string]any{{"rev": doc.rev}}})
		}
		last = item.seq
		if len(results) >= limit {
			break
		}
	}
	if len(results) < limit {
		last = f.seq
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "last_seq": strconv.FormatInt(last, 10)})
}

func (f *fakeGateway) doc(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/neocloud/"), "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case "GET":
		d, ok := f.docs[id]
		if !ok || d.deleted {
			http.Error(w, "not found", 404)
			return
		}
		body := map[string]any{}
		for k, v := range d.body {
			body[k] = v
		}
		body["_id"] = d.id
		body["_rev"] = d.rev
		_ = json.NewEncoder(w).Encode(body)
	case "PUT":
		var body map[string]any
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			http.Error(w, "bad body", 400)
			return
		}
		old, exists := f.docs[id]
		if exists && old.deleted {
			exists = false
		}
		if old, ok := body["_rev"].(string); ok && old != "" {
			if !exists || old != f.docs[id].rev {
				http.Error(w, "conflict", 409)
				return
			}
		}
		f.seq++
		n := 1
		if exists {
			n, _ = strconv.Atoi(strings.SplitN(f.docs[id].rev, "-", 2)[0])
			n++
		}
		rev := fmt.Sprintf("%d-abc", n)
		delete(body, "_rev")
		delete(body, "_id")
		f.docs[id] = &fakeDoc{id: id, rev: rev, body: body}
		f.history = append(f.history, fakeSeq{seq: f.seq, id: id, rev: rev})
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "rev": rev})
	default:
		http.Error(w, "method", 405)
	}
}

// put stores a document directly, as the tablet's replication would.
func (f *fakeGateway) put(id string, body map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	n := 1
	if d, ok := f.docs[id]; ok && !d.deleted {
		parsed, _ := strconv.Atoi(strings.SplitN(d.rev, "-", 2)[0])
		n = parsed + 1
	}
	rev := fmt.Sprintf("%d-abc", n)
	delete(body, "_rev")
	delete(body, "_id")
	f.docs[id] = &fakeDoc{id: id, rev: rev, body: body}
	f.history = append(f.history, fakeSeq{seq: f.seq, id: id, rev: rev})
}

// purge drops a document entirely, as SG's tombstone-less purge does: the
// changes feed reports it deleted and a GET answers 404.
func (f *fakeGateway) purge(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	rev := "0-gone"
	if d, ok := f.docs[id]; ok {
		rev = d.rev
	}
	f.docs[id] = &fakeDoc{id: id, rev: rev, deleted: true}
	f.history = append(f.history, fakeSeq{seq: f.seq, id: id, rev: rev, drop: true})
}

