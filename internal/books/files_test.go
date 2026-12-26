package books

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/depau/floox/internal/device"
)

func (h *harness) addFile(user int, id string, raw []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	m.WriteField("csrf", h.csrf[user])
	f, _ := m.CreateFormFile("book", "whatever.bin")
	f.Write(raw)
	m.Close()
	r := httptest.NewRequest("POST", "/library/"+id+"/file", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return h.do(user, r)
}

// local is a book as a tablet records one it has from its own storage and,
// after syncing with another server, believes it has uploaded.
func (h *harness) local(id, file string, raw []byte, more map[string]any) {
	h.t.Helper()
	fp, err := Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		h.t.Fatal(err)
	}
	body := map[string]any{"modeType": 4, "title": id, "name": file, "type": format(file), "hashTag": fp, "size": len(raw), "fileOriginSize": len(raw),
		"fetchSource": 0, "status": 0, "fileSyncStatus": 1, "progress": "40/100", "nativeAbsolutePath": "/storage/emulated/0/Books/" + file}
	for k, v := range more {
		body[k] = v
	}
	h.ingest(id, body)
}

// commits counts the commit points written for a book.
func (h *harness) commits(id string) (n int) {
	for _, doc := range h.revs.docs {
		if doc["documentUniqueId"] == id && doc["commitType"] == float64(4) {
			n++
		}
	}
	return n
}

func TestAddFile(t *testing.T) {
	h := setup(t)
	raw := epub(900, 'm')
	h.local("moved", "Walden.epub", raw, nil)
	page := h.get(0, "/library/moved").Body.String()
	if !strings.Contains(page, "No source file") || strings.Contains(page, "/library/moved/download") || strings.Contains(page, "send-dialog") {
		t.Fatal("a book without its file offers what needs it")
	}
	record, _ := json.Marshal(h.revs.docs[uidA+"#moved"])

	w := h.addFile(0, "moved", epub(900, 'x'))
	if w.Header().Get("Location") != "/library/moved?notice=otherfile" {
		t.Fatalf("wrong file: %d %s", w.Code, w.Header().Get("Location"))
	}
	if page = h.get(0, w.Header().Get("Location")).Body.String(); !strings.Contains(page, "Choose Walden.epub.") {
		t.Fatal("the page doesn't say which file")
	}
	if w = h.addFile(1, "moved", raw); w.Code != 404 {
		t.Fatalf("bob adds to alice's book: %d", w.Code)
	}
	if h.commits("moved") != 0 {
		t.Fatal("tablets were told about a file that isn't there")
	}

	if w = h.addFile(0, "moved", raw); w.Header().Get("Location") != "/library/moved?notice=fileadded" {
		t.Fatalf("add file: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w = h.get(0, "/library/moved/download"); !bytes.Equal(w.Body.Bytes(), raw) || !strings.Contains(w.Header().Get("Content-Disposition"), "Walden.epub") {
		t.Fatalf("download = %d %s", w.Code, w.Header().Get("Content-Disposition"))
	}
	if w = h.ossGet(uidA + "/reader/moved/book/moved.epub"); !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("another tablet can't fetch it: %d", w.Code)
	}
	if after, _ := json.Marshal(h.revs.docs[uidA+"#moved"]); !bytes.Equal(after, record) {
		t.Fatalf("the tablet's record changed:\n%s\n%s", record, after)
	}
	if h.commits("moved") != 1 {
		t.Fatalf("commits = %d", h.commits("moved"))
	}
}

// Notes saved into a PDF are appended to the file the tablet knows.
func TestAddFileCutsNotesOffPDF(t *testing.T) {
	h := setup(t)
	raw := epub(900, 'p')
	h.local("paper", "Paper.pdf", raw, map[string]any{"size": len(raw) + 40})
	if w := h.addFile(0, "paper", append(slices.Clone(raw), bytes.Repeat([]byte("n"), 40)...)); w.Header().Get("Location") != "/library/paper?notice=fileadded" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if w := h.get(0, "/library/paper/download"); !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("stored %d bytes, want %d", w.Body.Len(), len(raw))
	}
}

func TestAddFileMakesCloudBookOurs(t *testing.T) {
	h := setup(t)
	raw := epub(700, 'c')
	h.local("dav", "Moby.epub", raw, map[string]any{"fetchSource": 19, "nativeAbsolutePath": "/storage/emulated/0/.ksync/NetDisk/WEBDAV/a/Moby.epub"})
	at := h.addFile(0, "dav", raw).Header().Get("Location")
	id := strings.TrimSuffix(strings.TrimPrefix(at, "/library/"), "?notice=fileadded")
	b, err := h.books.Get(context.Background(), "alice", id)
	if id == "dav" || err != nil || !b.Downloadable() || b.Percent != 40 {
		t.Fatalf("%s: %+v, %v", at, b, err)
	}
	if h.get(0, "/library/dav").Code != 404 {
		t.Fatal("the cloud-storage entry stayed")
	}
}

func TestCompanionUploadsMissingFiles(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	raw, other := epub(900, 'm'), epub(800, 'o')
	h.local("moved", "Walden.epub", raw, nil)
	h.local("dav", "Moby.epub", other, map[string]any{"fetchSource": 19})
	h.local("gone", "Emma.epub", other, map[string]any{"status": 1})
	h.local("odd", "Notes.exe", epub(600, 'e'), nil)
	if h.upload(0, "Uploaded.epub", epub(700, 'u')).Code != 303 {
		t.Fatal("upload failed")
	}
	if _, err := h.db.NewInsert().Model(&device.Device{ID: "tablet", UserID: "alice", Name: "Note Air 2 Plus", CompanionHash: device.TokenHash("token"), CreatedAt: 1}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body []byte, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/boox/device/books"+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.devices.ServeHTTP(w, r)
		return w
	}
	if w := call("POST", "", []byte("{}"), "wrong"); w.Code != 401 {
		t.Fatalf("unknown companion: %d", w.Code)
	}
	list := func() []missingFile {
		var out struct{ Books []missingFile }
		if w := call("POST", "", []byte("{}"), "token"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		return out.Books
	}
	if got := list(); !reflect.DeepEqual(got, []missingFile{{"moved", "/storage/emulated/0/Books/Walden.epub", int64(len(raw)), "moved"}}) {
		t.Fatalf("missing = %+v", got)
	}
	var read struct{ Read []position }
	if err := json.Unmarshal(call("POST", "", []byte("{}"), "token").Body.Bytes(), &read); err != nil || !slices.Contains(read.Read, position{ID: "moved", Progress: "40/100"}) {
		t.Fatalf("read = %+v, %v", read, err)
	}
	for _, step := range []struct {
		id   string
		body []byte
		want int
	}{{"moved", other, 422}, {"nothing", raw, 404}, {"moved", raw, 204}, {"moved", raw, 204}} {
		if w := call("PUT", "/"+step.id, step.body, "token"); w.Code != step.want {
			t.Fatalf("PUT %s = %d, want %d", step.id, w.Code, step.want)
		}
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("still missing %+v", got)
	}
	if w := h.get(0, "/library/moved/download"); !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("download = %d", w.Code)
	}
}

func (h *harness) selected(form url.Values) (*httptest.ResponseRecorder, url.Values) {
	h.t.Helper()
	w := h.post(0, "/library/selected", form)
	at, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		h.t.Fatal(err)
	}
	return w, at.Query()
}

func (h *harness) unzip(w *httptest.ResponseRecorder) map[string]string {
	h.t.Helper()
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		h.t.Fatalf("%d, no zip: %v", w.Code, err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		r, _ := f.Open()
		raw, err := io.ReadAll(r)
		if err != nil {
			h.t.Fatal(err)
		}
		out[f.Name] = string(raw)
	}
	return out
}

func TestSelectedBooks(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.ingest("fiction", map[string]any{"modeType": 3, "name": "Fiction", "status": 0})
	var ids []string
	for i := range 3 { // two of them with the same file name
		w := h.upload(0, []string{"Walden.epub", "walden.epub", "Emma.epub"}[i], epub(500+i, byte('a'+i)))
		ids = append(ids, strings.TrimPrefix(w.Header().Get("Location"), "/library/"))
	}
	h.local("tablet", "Only.epub", epub(400, 'z'), map[string]any{"readingStatus": 1})
	h.ingest("mark", map[string]any{"modeType": 1, "documentId": "tablet", "quote": "A synthetic quote.", "pageNumber": 1, "status": 0})
	all := append(slices.Clone(ids), "tablet")

	if _, q := h.selected(url.Values{"action": {"download"}}); q.Get("notice") != "none" {
		t.Fatalf("nothing picked: %v", q)
	}
	w, _ := h.selected(url.Values{"action": {"download"}, "book": all})
	files := h.unzip(w)
	if len(files) != 3 || files["Walden.epub"] != string(epub(500, 'a')) || files["walden (2).epub"] != string(epub(501, 'b')) || files["Emma.epub"] != string(epub(502, 'c')) {
		t.Fatalf("zip holds %d files", len(files))
	}
	if _, q := h.selected(url.Values{"action": {"download"}, "book": {"tablet"}}); q.Get("notice") != "nofile" {
		t.Fatalf("no file: %v", q)
	}
	w, _ = h.selected(url.Values{"action": {"annotations"}, "book": all})
	if files = h.unzip(w); len(files) != 1 || !strings.Contains(files["tablet.md"], "A synthetic quote.") {
		t.Fatalf("annotations = %v", files)
	}
	if _, q := h.selected(url.Values{"action": {"annotations"}, "book": ids}); q.Get("notice") != "nomarks" {
		t.Fatalf("no annotations: %v", q)
	}

	// "all" follows the filter, whatever is ticked.
	filter := url.Values{"all": {"1"}, "book": {ids[0]}, "status": {"reading"}, "q": {"tab"}, "sort": {"name"}}
	move := url.Values{"action": {"move"}, "shelf": {"fiction"}}
	for k, v := range filter {
		move[k] = v
	}
	if _, q := h.selected(move); q.Get("notice") != "moved" || q.Get("n") != "1" || q.Get("status") != "reading" || q.Get("q") != "tab" {
		t.Fatalf("move all matching: %v", q)
	}
	shelf := func(id string) string {
		b, err := h.books.Get(ctx, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		return b.Shelf
	}
	if shelf("tablet") != "fiction" || shelf(ids[0]) != "" {
		t.Fatal("moved the wrong books")
	}
	for _, form := range []url.Values{{}, {"shelf": {"new"}, "shelf-name": {"  "}}} {
		form["action"], form["book"] = []string{"move"}, ids
		if _, q := h.selected(form); q.Get("notice") != "shelf" {
			t.Fatalf("%v: %v", form, q)
		}
	}
	for range 2 { // the second time the shelf exists
		h.selected(url.Values{"action": {"move"}, "book": ids[:2], "shelf": {"new"}, "shelf-name": {" Essays "}})
	}
	shelves, _ := h.books.Shelves(ctx, "alice")
	if len(shelves) != 2 || shelves[0].Name != "Essays" || shelves[0].Count != 2 || shelf(ids[1]) != shelves[0].ID {
		t.Fatalf("shelves = %+v", shelves)
	}

	if _, q := h.selected(url.Values{"action": {"send"}, "book": all}); q.Get("notice") != "nobody" {
		t.Fatalf("no person: %v", q)
	}
	if _, q := h.selected(url.Values{"action": {"send"}, "book": all, "to": {"bob"}}); q.Get("notice") != "sentall" || q.Get("n") != "3" || q.Get("nofile") != "1" {
		t.Fatalf("send: %v", q)
	}
	if _, q := h.selected(url.Values{"action": {"send"}, "book": ids, "to": {"bob"}}); q.Get("n") != "" || q.Get("has") != "3" {
		t.Fatalf("send again: %v", q)
	}

	// Bob can't act on alice's books, however he names them.
	if w := h.post(1, "/library/selected", url.Values{"action": {"remove"}, "book": {"tablet"}}); !strings.Contains(w.Header().Get("Location"), "notice=none") {
		t.Fatalf("bob: %s", w.Header().Get("Location"))
	}
}

func TestRemoveAndUndo(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.ingest("fiction", map[string]any{"modeType": 3, "name": "Fiction", "status": 0})
	h.local("one", "One.epub", epub(400, '1'), nil)
	h.local("two", "Two.epub", epub(400, '2'), nil)
	h.local("before", "Before.epub", epub(400, '3'), map[string]any{"status": 1, "updatedAt": 1000}) // removed long ago
	if err := h.books.MoveToShelf(ctx, "alice", "one", "fiction"); err != nil {
		t.Fatal(err)
	}
	w, q := h.selected(url.Values{"action": {"remove"}, "book": {"one", "two"}, "sort": {"name"}})
	if q.Get("notice") != "removed" || q.Get("n") != "2" {
		t.Fatalf("remove: %v", q)
	}
	page := h.get(0, w.Header().Get("Location")).Body.String()
	if !strings.Contains(page, "2 books removed") || !strings.Contains(page, `name="from" value="`+q.Get("from")+`"`) || strings.Contains(page, `href="/library/one"`) {
		t.Fatal("no Undo on the page, or the book is still there")
	}
	undo := url.Values{"action": {"undo"}, "from": {q.Get("from")}, "to": {q.Get("to")}}
	h.post(1, "/library/selected", undo) // bob's undo is his own
	if _, err := h.books.Get(ctx, "alice", "one"); err == nil {
		t.Fatal("bob put alice's book back")
	}
	if _, q = h.selected(undo); q.Get("notice") != "restored" || q.Get("n") != "2" {
		t.Fatalf("undo: %v", q)
	}
	if b, err := h.books.Get(ctx, "alice", "one"); err != nil || b.Shelf != "fiction" || b.Percent != 40 {
		t.Fatalf("restored %+v, %v", b, err)
	}
	if _, err := h.books.Get(ctx, "alice", "before"); err == nil {
		t.Fatal("undo put back a book removed earlier")
	}
	if _, q = h.selected(undo); q.Get("n") != "0" {
		t.Fatalf("undo twice: %v", q)
	}
	// From the book page too.
	at, _ := url.Parse(h.post(0, "/library/one", url.Values{"action": {"remove"}}).Header().Get("Location"))
	if n, err := h.books.Restore(ctx, "alice", atoi(at.Query().Get("from")), atoi(at.Query().Get("to"))); n != 1 || err != nil {
		t.Fatalf("undo from the book page: %d, %v", n, err)
	}
}

func atoi(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func TestLibraryCountsBooksWithoutFile(t *testing.T) {
	h := setup(t)
	for i := range 30 {
		h.local(fmt.Sprint("b", i), fmt.Sprint(i, ".epub"), epub(400, byte(i)), nil)
	}
	h.upload(0, "Here.epub", epub(500, 'h'))
	l, err := h.books.List(context.Background(), "alice", Filter{Sort: "added"})
	if err != nil || l.Total != 31 || l.NoFile != 30 || !l.Books[0].Downloadable() || l.Books[1].Downloadable() {
		t.Fatalf("total %d, without file %d, %v", l.Total, l.NoFile, err)
	}
}
