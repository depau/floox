package notes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/page/fixturegen"
	pb "github.com/depau/floox/internal/page/proto"
	"github.com/depau/floox/internal/web"
	"google.golang.org/protobuf/proto"
)

type harness struct {
	notes   *Service
	devices *device.Service
	journal *journal.Journal
	handler http.Handler
	cookies [2]*http.Cookie
}

const uid = "aaaa1111bbbb2222cccc3333"

func setup(t *testing.T) *harness {
	t.Helper()
	db := dbtest.Open(t)
	dir := t.TempDir()
	blobs := blob.NewLocal(filepath.Join(dir, "blobs"))
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	h := &harness{devices: &device.Service{DB: db, Objects: blobs}, journal: journal.New(db)}
	for i, id := range []string{"alice", "bob"} {
		user, err := auth.AddUser(context.Background(), db, id+"@floox.test", id, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE users SET boox_uid = ? WHERE id = ?`, uid+id, user.ID); err != nil {
			t.Fatal(err)
		}
		// Stable ids make cache ownership visible to the assertions.
		if _, err = db.Exec(`UPDATE users SET id = ? WHERE id = ?`, id, user.ID); err != nil {
			t.Fatal(err)
		}
		user.ID = id
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(context.Background(), rec, user); err != nil {
			t.Fatal(err)
		}
		h.cookies[i] = rec.Result().Cookies()[0]
	}
	h.notes = Register(srv, h.journal, h.devices, blobs, dir)
	t.Cleanup(h.notes.Close)
	h.handler = web.Gzip(srv.Sessions(srv.Mux))
	return h
}
func (h *harness) get(target string, user int) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.AddCookie(h.cookies[user])
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}
func (h *harness) ingest(t *testing.T, seed int64, pages int) *fixturegen.Fixture {
	t.Helper()
	ctx := context.Background()
	f := fixturegen.Notebook(seed, pages)
	var body map[string]any
	if err := json.Unmarshal(f.Metadata, &body); err != nil {
		t.Fatal(err)
	}
	id := body["uniqueId"].(string)
	body["_id"] = id
	body["user"] = uid + "alice"
	body["dbId"] = uid + "alice-NOTE_TREE"
	for key, raw := range f.Assets {
		if err := h.devices.PutObject(ctx, "alice", uid+"alice/note/"+id+"/"+key, "", raw); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := h.devices.List(ctx, "alice", uid+"alice/note/"+id+"/")
	if err != nil || len(objects) != len(f.Assets) {
		t.Fatalf("fixture assets unavailable: got %d want %d: %v", len(objects), len(f.Assets), err)
	}
	if err = h.journal.Ingest(ctx, "alice", journal.Doc{DocID: id, Rev: "1-fixture", Body: raw}); err != nil {
		t.Fatal(err)
	}
	return f
}
func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("ingest did not render cache")
		case <-tick.C:
		}
	}
}
func TestNotebookIngestCacheAndIsolation(t *testing.T) {
	h := setup(t)
	h.ingest(t, 7, 3)
	ctx := context.Background()
	n, err := h.notes.snapshot(ctx, "alice", "fixture-7")
	if err != nil {
		t.Fatal(err)
	}
	cached := h.notes.cachePath(n, "p1", 936)
	waitFile(t, cached)
	// The completion marker is written only once both PNG sizes have landed.
	waitFile(t, h.notes.cachePath(n, "p1", 468)+".version")
	list := h.get("/notes", 0)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "Fixture Notebook 7") || !strings.Contains(list.Body.String(), "3 pages") {
		t.Fatalf("list %d: %s", list.Code, list.Body.String())
	}
	viewer := h.get("/notes/fixture-7?page=2", 0)
	if viewer.Code != 200 || !strings.Contains(viewer.Body.String(), `class="page-strip"`) || !strings.Contains(viewer.Body.String(), "Page 2 of 3") {
		t.Fatalf("viewer %d: %s", viewer.Code, viewer.Body.String())
	}
	before, err := os.Stat(cached)
	if err != nil {
		t.Fatal(err)
	}
	target := imageURL(n.id, 1, 936, n.version)
	image := h.get(target, 0)
	if image.Code != 200 || !strings.Contains(image.Header().Get("Cache-Control"), "private") {
		t.Fatalf("image %d", image.Code)
	}
	decoded, err := png.DecodeConfig(bytes.NewReader(image.Body.Bytes()))
	if err != nil || decoded.Width != 936 {
		t.Fatalf("PNG %v %v", decoded, err)
	}
	after, err := os.Stat(cached)
	if err != nil || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("cache hit rerendered page")
	}
	if err = os.Remove(cached); err != nil {
		t.Fatal(err)
	}
	if image = h.get(target, 0); image.Code != 200 {
		t.Fatalf("on demand %d", image.Code)
	}
	for _, path := range []string{"/notes/fixture-7", target} {
		if got := h.get(path, 1); got.Code != 404 {
			t.Fatalf("isolation %s: %d", path, got.Code)
		}
	}
	if got := h.get("/notes", 1); strings.Contains(got.Body.String(), "Fixture Notebook 7") {
		t.Fatal("notebook leaked into list")
	}
	if r, err := h.devices.Open(ctx, "bob", n.prefix+"template/json/p1.template_json"); err == nil {
		r.Close()
		t.Fatal("object reader crossed user boundary")
	}
	for _, path := range []string{"/notes/fixture-7?page=4", "/notes/fixture-7/pages/0@468.png", "/notes/fixture-7/pages/1@100.png"} {
		if got := h.get(path, 0); got.Code != 404 {
			t.Fatalf("invalid page %s: %d", path, got.Code)
		}
	}
}
func TestUploadRefreshesCachedPage(t *testing.T) {
	h := setup(t)
	f := h.ingest(t, 9, 1)
	ctx := context.Background()
	n, err := h.notes.snapshot(ctx, "alice", "fixture-9")
	if err != nil {
		t.Fatal(err)
	}
	waitFile(t, h.notes.cachePath(n, "p1", 468)+".version")
	old := h.get(imageURL(n.id, 1, 936, n.version), 0).Body.Bytes()
	template := "template/json/p1.template_json"
	var data map[string]any
	json.Unmarshal(f.Assets[template], &data)
	props := data["properties"].(map[string]any)
	props["layoutType"] = "LayoutBlank"
	raw, _ := json.Marshal(data)
	if err = h.devices.PutObject(ctx, "alice", n.prefix+template, "", raw); err != nil {
		t.Fatal(err)
	}
	updated, err := h.notes.snapshot(ctx, "alice", "fixture-9")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		version, _ := os.ReadFile(h.notes.cachePath(n, "p1", 468) + ".version")
		if string(version) == updated.version {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("upload hook did not rerender")
		}
		time.Sleep(20 * time.Millisecond)
	}
	image := h.get(imageURL(updated.id, 1, 936, updated.version), 0)
	if image.Code != 200 || bytes.Equal(old, image.Body.Bytes()) {
		t.Fatalf("uploaded template did not refresh image: status=%d versions=%s/%s", image.Code, n.version, updated.version)
	}
	if got := h.get(imageURL(n.id, 1, 936, n.version), 0); got.Code != 307 {
		t.Fatalf("stale immutable URL %d", got.Code)
	}
}
func TestFolders(t *testing.T) {
	h := setup(t)
	f := h.ingest(t, 12, 1)
	ctx := context.Background()
	folder := map[string]any{"uniqueId": "work", "type": 0, "status": 1, "title": "Work", "dbId": uid + "alice-NOTE_TREE"}
	raw, err := json.Marshal(folder)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.journal.Ingest(ctx, "alice", journal.Doc{DocID: "work", Body: raw}); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err = json.Unmarshal(f.Metadata, &body); err != nil {
		t.Fatal(err)
	}
	body["parentUniqueId"] = "work"
	body["dbId"] = uid + "alice-NOTE_TREE"
	raw, err = json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.journal.Ingest(ctx, "alice", journal.Doc{DocID: "fixture-12", Body: raw}); err != nil {
		t.Fatal(err)
	}
	root := h.get("/notes", 0)
	if root.Code != 200 || !strings.Contains(root.Body.String(), "Work") || !strings.Contains(root.Body.String(), "1 notebook<") || strings.Contains(root.Body.String(), "Fixture Notebook 12") {
		t.Fatalf("folder listing %d: %s", root.Code, root.Body.String())
	}
	child := h.get("/notes?folder=work", 0)
	if child.Code != 200 || !strings.Contains(child.Body.String(), "Fixture Notebook 12") || !strings.Contains(child.Body.String(), `aria-label="Breadcrumb"`) {
		t.Fatalf("folder contents %d: %s", child.Code, child.Body.String())
	}
	if got := h.get("/notes?folder=work", 1); got.Code != 404 {
		t.Fatalf("folder isolation: %d", got.Code)
	}
}

func TestFiftyPageNotebookLatency(t *testing.T) {
	h := setup(t)
	h.ingest(t, 50, 50)
	n, err := h.notes.snapshot(context.Background(), "alice", "fixture-50")
	if err != nil {
		t.Fatal(err)
	}
	waitFile(t, h.notes.cachePath(n, "p1", 468)+".version")
	for _, target := range []string{"/notes/fixture-50", imageURL(n.id, 1, 936, n.version)} {
		var durations []time.Duration
		for range 5 {
			start := time.Now()
			response := h.get(target, 0)
			elapsed := time.Since(start)
			if response.Code != 200 {
				t.Fatalf("%s: %d", target, response.Code)
			}
			durations = append(durations, elapsed)
		}
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		t.Logf("%s median %s", target, durations[2])
		if durations[2] >= 300*time.Millisecond {
			t.Fatalf("median %s exceeds 300ms", durations[2])
		}
	}
}

// onePagePDF is a one-page PDF with one thick black line.
func onePagePDF() []byte {
	content := "20 w 0 0 m 1404 936 l S\n"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1404 1872] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	var xref strings.Builder
	for i, o := range objs {
		fmt.Fprintf(&xref, "%010d 00000 n \n", b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	start := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n%strailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref.String(), len(objs)+1, start)
	return b.Bytes()
}

func TestNotebookPDF(t *testing.T) {
	h := setup(t)
	h.ingest(t, 7, 3)
	ctx := context.Background()
	pdfPages := regexp.MustCompile(`/Type\s*/Page[^s]`)
	download := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		got := h.get("/notes/fixture-7/download.pdf"+query, 0)
		if got.Code != 200 || got.Header().Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(got.Body.Bytes(), []byte("%PDF-")) {
			t.Fatalf("download%s: %d %s", query, got.Code, got.Header().Get("Content-Type"))
		}
		if n := len(pdfPages.FindAll(got.Body.Bytes(), -1)); n != 3 {
			t.Fatalf("download%s: %d pages", query, n)
		}
		return got
	}
	got := download("")
	if d := got.Header().Get("Content-Disposition"); d != `attachment; filename="Fixture Notebook 7.pdf"` {
		t.Fatalf("disposition %q", d)
	}
	if body := h.get("/notes/fixture-7", 0).Body.String(); !strings.Contains(body, "/notes/fixture-7/download.pdf") || strings.Contains(body, "without background") {
		t.Fatal("viewer: want one download, no background choice")
	}
	// Draw the second page over a PDF.
	n, err := h.notes.snapshot(ctx, "alice", "fixture-7")
	if err != nil {
		t.Fatal(err)
	}
	pages, err := proto.Marshal(&pb.VirtualPageList{Proto: []*pb.VirtualPage{
		{PageId: "p1", OrderIndex: 0}, {PageId: "p3", OrderIndex: 2},
		{PageId: "p2", OrderIndex: 1, ContentType: "import_pdf", ContentRelativePath: "document/fixture-7/bg.pdf", ContentPageId: `{"pageIndex":0}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for key, raw := range map[string][]byte{"bg.pdf": onePagePDF(), "virtual/page/pb/v1": pages} {
		if err = h.devices.PutObject(ctx, "alice", n.prefix+key, "", raw); err != nil {
			t.Fatal(err)
		}
	}
	if body := h.get("/notes/fixture-7", 0).Body.String(); !strings.Contains(body, "/notes/fixture-7/download.pdf?background=0") {
		t.Fatal("viewer: no background choice")
	}
	with, without := download(""), download("?background=0")
	if with.Body.Len() <= without.Body.Len() {
		t.Fatalf("background adds nothing: %d <= %d bytes", with.Body.Len(), without.Body.Len())
	}
	for _, path := range []string{"/notes/fixture-7/download.pdf", "/notes/nope/download.pdf"} {
		if got := h.get(path, 1); got.Code != 404 {
			t.Fatalf("%s for bob: %d", path, got.Code)
		}
	}
}

func TestFilename(t *testing.T) {
	for title, want := range map[string]string{"": "Notebook", " ../a/b: c?.": "_a_b_ c_", "Ünïcode \x00x": "Ünïcode _x"} {
		if got := filename(title); got != want {
			t.Errorf("filename(%q) = %q, want %q", title, got, want)
		}
	}
}
