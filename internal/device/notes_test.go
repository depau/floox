package device

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/replicator"
	"github.com/google/uuid"
)

const notesPath = "/api/v1/boox/device/notes"

func TestMoveNotes(t *testing.T) {
	s, userID := newTestService(t)
	j := journal.New(s.DB)
	j.UseRevisions(replicator.New(s.DB, s.Objects, j))
	s.CommitNotes = j.CommitNotes
	ctx := t.Context()
	// The app asks right after enrolling, before it signs the tablet in.
	profile := enrollTest(t, s, userID, uuid.NewString())
	uid := profile["nativeUid"].(string)
	headers := map[string]string{"Authorization": "Bearer " + profile["companionToken"].(string)}
	other, err := auth.AddUser(ctx, s.DB, "other@floox.test", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	otherUID, err := EnsureUID(ctx, s.DB, other.ID)
	if err != nil {
		t.Fatal(err)
	}

	record := func(user, uid, id string, body map[string]any) {
		t.Helper()
		body["uniqueId"], body["user"], body["dbId"] = id, uid, uid+"-NOTE_TREE"
		raw, _ := json.Marshal(body)
		if err := j.Ingest(ctx, user, journal.Doc{DocID: id, Rev: "1-a", Body: raw}); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(user, key string) {
		t.Helper()
		if err := s.PutObject(ctx, user, key, "", []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(input map[string]any) string {
		t.Helper()
		w := request(t, s, "POST", notesPath, input, headers)
		if w.Code != 200 {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
		}
		return strings.TrimSpace(w.Body.String())
	}
	want := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("got %s\nwant %s", got, want)
		}
	}
	const complete = `{"deleted":[],"absent":[],"missing":[]}`
	// bodies returns the user's sync records that carry key.
	bodies := func(user, key string) (out []map[string]any) {
		t.Helper()
		var raws []string
		if err := s.DB.NewSelect().TableExpr("docs").Column("body").Where("user_id = ?", user).Scan(ctx, &raws); err != nil {
			t.Fatal(err)
		}
		for _, raw := range raws {
			var body map[string]any
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Fatal(err)
			}
			if body[key] != nil {
				out = append(out, body)
			}
		}
		return out
	}

	record(userID, uid, "live", map[string]any{"type": 1, "status": 1})
	record(userID, uid, "second", map[string]any{"type": 1, "status": 1})
	record(userID, uid, "folder", map[string]any{"type": 0, "status": 1})
	record(userID, uid, "bin", map[string]any{"type": 1, "status": 0})
	record(userID, uid, "purged", map[string]any{"type": 1, "status": 2})
	record(userID, uid, "tombstone", map[string]any{"type": 1, "status": 1})
	for _, id := range []string{"tombstone", "bare-tombstone"} {
		if err := j.Ingest(ctx, userID, journal.Doc{DocID: id, Rev: "2-a", Deleted: true}); err != nil {
			t.Fatal(err)
		}
	}
	// Another user's notes and files never count, whatever they are named.
	record(other.ID, otherUID, "foreign", map[string]any{"type": 1, "status": 1})
	record(other.ID, otherUID, "live", map[string]any{"type": 1, "status": 0})
	upload(other.ID, uid+"/note/live/shape/b.zip")
	upload(other.ID, otherUID+"/note/live/shape/b.zip")
	upload(userID, uid+"/note/live/shape/a.zip")
	upload(userID, uid+"/note/second/shape/a.zip")

	want(ask(map[string]any{
		"ids":    []string{"live", "folder", "bin", "purged", "tombstone", "bare-tombstone", "foreign", "new"},
		"files":  []string{"live/shape/a.zip", "live/shape/b.zip"},
		"finish": true,
	}), `{"deleted":["bin","purged","tombstone","bare-tombstone"],"absent":["foreign","new"],"missing":["live/shape/b.zip"]}`)
	want(ask(map[string]any{}), complete)

	// Incomplete in any one way, or not finished: nothing is written.
	for _, input := range []map[string]any{
		{"ids": []string{"live", "bin"}, "finish": true},
		{"ids": []string{"live", "new"}, "finish": true},
		{"ids": []string{"live"}, "files": []string{"live/shape/b.zip"}, "finish": true},
		{"ids": []string{"live"}, "files": []string{"live/shape/a.zip"}},
	} {
		ask(input)
	}
	if n := len(bodies(userID, "commitType")) + len(bodies(userID, "msgType")); n != 0 {
		t.Fatalf("%d records written before the upload was complete", n)
	}

	finish := map[string]any{"ids": []string{"live", "second", "folder"}, "files": []string{"live/shape/a.zip"}, "finish": true}
	for range 2 {
		want(ask(finish), complete)
	}
	commits, messages := bodies(userID, "commitType"), bodies(userID, "msgType")
	if len(commits) != 2 || len(messages) != 1 {
		t.Fatalf("%d commits and %d messages, want 2 and 1", len(commits), len(messages))
	}
	for _, c := range commits {
		if id := c["documentUniqueId"]; id != "live" && id != "second" {
			t.Fatalf("commit for %v", id)
		}
		if fmt.Sprint(c["commitType"], c["commitStatus"], c["recordType"]) != "1 1 1" || c["dbId"] != uid+"-NOTE_TREE" || c["user"] != uid {
			t.Fatalf("commit %v", c)
		}
	}
	if m := messages[0]; m["replicatorName"] != "NOTE_TREE" || m["dbId"] != uid+"-MESSAGE" {
		t.Fatalf("message %v", m)
	}

	// A file that arrives later renews that notebook's commit in place.
	if _, err := s.DB.NewUpdate().TableExpr("docs").Set("updated_at = 1").
		Where("user_id = ? AND doc_id = ?", userID, commits[0]["uniqueId"]).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	want(ask(finish), complete)
	commits, messages = bodies(userID, "commitType"), bodies(userID, "msgType")
	if len(commits) != 2 || len(messages) != 2 {
		t.Fatalf("%d commits and %d messages, want 2 and 2", len(commits), len(messages))
	}
	if n := len(bodies(other.ID, "commitType")) + len(bodies(other.ID, "msgType")); n != 0 {
		t.Fatalf("%d records written for another user", n)
	}
}

func TestMoveNotesRejects(t *testing.T) {
	s, userID := newTestService(t)
	profile := enrollTest(t, s, userID, uuid.NewString())
	post := func(input any, token string) *httptest.ResponseRecorder {
		return request(t, s, "POST", notesPath, input, map[string]string{"Authorization": "Bearer " + token})
	}
	companion := profile["companionToken"].(string)
	many := make([]string, maxNotes+1)
	for i := range many {
		many[i] = fmt.Sprintf("n%d/f", i)
	}
	for name, input := range map[string]any{
		"parent":        map[string]any{"files": []string{"../reader/x"}},
		"inner parent":  map[string]any{"files": []string{"n/../../x"}},
		"absolute":      map[string]any{"files": []string{"/n/x"}},
		"empty segment": map[string]any{"files": []string{"n//x"}},
		"backslash":     map[string]any{"files": []string{`n\..\x/y`}},
		"no notebook":   map[string]any{"files": []string{"x"}},
		"empty file":    map[string]any{"files": []string{""}},
		"empty id":      map[string]any{"ids": []string{""}},
		"id with path":  map[string]any{"ids": []string{"a/b"}},
		"NUL in id":     map[string]any{"ids": []string{"a\x00"}},
		"long id":       map[string]any{"ids": []string{strings.Repeat("a", 129)}},
		"too many":      map[string]any{"files": many},
		"unknown field": map[string]any{"title": "x"},
		"too large":     map[string]any{"files": []string{"n/" + strings.Repeat("a", 65536)}},
	} {
		if w := post(input, companion); w.Code != 400 {
			t.Errorf("%s: HTTP %d: %s", name, w.Code, w.Body.String())
		}
	}
	if w := post(map[string]any{}, signinTest(t, s, profile, "")); w.Code != 401 {
		t.Errorf("native bearer: HTTP %d", w.Code)
	}
}
