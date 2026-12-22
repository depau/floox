package journal

import (
	"context"
	"fmt"
	"sync"
)

// fakeRevisions is an in-memory Revisions keyed by document id.
type fakeRevisions struct {
	mu   sync.Mutex
	docs map[string]map[string]any
	n    int
}

func (f *fakeRevisions) Current(_ context.Context, _, docID string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.docs[docID], nil
}

func (f *fakeRevisions) Atomically(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

func (f *fakeRevisions) Put(_ context.Context, _ string, doc map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := doc["_id"].(string)
	if cur := f.docs[id]; cur != nil && cur["_rev"] != doc["_rev"] {
		return "", fmt.Errorf("conflict on %s", id)
	}
	stored := map[string]any{}
	for k, v := range doc {
		stored[k] = v
	}
	f.n++
	stored["_rev"] = fmt.Sprintf("%d-x", f.n)
	f.docs[id] = stored
	return stored["_rev"].(string), nil
}
