package store

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/db"
)

// shelf serves n books at /opds/, and 404 without the slash, like gutenberg.org.
func shelf(t *testing.T, name string, n int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/opds/":
			var entries strings.Builder
			for i := range n {
				fmt.Fprintf(&entries, `<entry><id>%[1]s:%[2]d</id><title>%[1]s %[2]d.</title><link rel="http://opds-spec.org/acquisition" type="application/epub+zip" href="/%[2]d.epub"/></entry>`, name, i)
			}
			fmt.Fprintf(w, acquisition, name, entries.String())
		case "/page":
			fmt.Fprint(w, "<html><body>Hello<br></body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCatalogueSave(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	if _, err := h.store.DB.NewRaw("UPDATE users SET is_admin = TRUE").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	srv := shelf(t, "Shelf", 1)
	save := func(id, name, address string) (int, string) {
		w := h.do("POST", "/settings/catalogues", url.Values{"csrf": {h.csrf}, "action": {"save"}, "id": {id}, "name": {name}, "url": {address}}, h.cookie)
		return w.Code, w.Body.String()
	}
	for address, want := range map[string]string{
		srv.URL + "/opds":           "the server answered 404 Not Found",
		srv.URL + "/page":           "the answer is not an OPDS feed",
		"http://127.0.0.1:1/?k=k3y": "refused",
	} {
		if code, body := save("", "Broken", address); code != 400 || !strings.Contains(body, "Could not open the OPDS feed") || !strings.Contains(body, want) {
			t.Errorf("%s: %d, want 400 with %q", address, code, want)
		}
	}
	if list, _ := h.store.catalogues(ctx); len(list) != 0 {
		t.Fatalf("a broken catalogue was saved: %+v", list)
	}
	if code, body := save("", "Shelf", " "+srv.URL+"/opds/ "); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	list, err := h.store.catalogues(ctx)
	if err != nil || len(list) != 1 || list[0].URL != srv.URL+"/opds/" {
		t.Fatalf("saved %+v %v", list, err)
	}
	if body := h.do("GET", "/store?full=1", nil, h.cookie).Body.String(); !strings.Contains(body, "Shelf 0.") {
		t.Error("its book is not in the Store")
	}
	srv.Close()
	if code, _ := save(list[0].ID, "Renamed", srv.URL+"/opds/"); code != 303 {
		t.Errorf("rename while it is down: %d", code)
	}
	// Saved by an earlier version, without the slash: still the same catalogue.
	if _, err := h.store.DB.NewRaw("UPDATE catalogues SET url = ?", srv.URL+"/opds").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	h.store.setFixed(ctx, []config.Catalogue{{ID: "env-shelf", Name: "Shelf", URL: srv.URL + "/opds/"}})
	if list, err := h.store.catalogues(ctx); err != nil || len(list) != 1 || list[0].ID != "env-shelf" {
		t.Errorf("not taken over: %+v %v", list, err)
	}
}

func TestStoreCataloguesTakeTurns(t *testing.T) {
	h := setup(t)
	for i, c := range []*httptest.Server{shelf(t, "Big", 60), shelf(t, "Small", 3), shelf(t, "Down", 1)} {
		if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES (?, ?, ?, '', '', 1)`, fmt.Sprint("c", i), []string{"Big", "Small", "Down"}[i], c.URL+[]string{"/opds/", "/opds/", "/opds"}[i]); err != nil {
			t.Fatal(err)
		}
	}
	titles := regexp.MustCompile(`(Big|Small) \d+\.`)
	seen := map[string]int{}
	for page := 1; page <= 3; page++ {
		body := h.do("GET", fmt.Sprintf("/store?full=1&page=%d", page), nil, h.cookie).Body.String()
		if !strings.Contains(body, "Could not reach Down.") {
			t.Errorf("page %d hides that a catalogue is down", page)
		}
		here := map[string]bool{}
		for _, title := range titles.FindAllString(body, -1) {
			here[title] = true
		}
		for title := range here {
			seen[title] = page
		}
		if want := []int{24, 24, 15}[page-1]; len(here) != want {
			t.Errorf("page %d has %d books, want %d", page, len(here), want)
		}
	}
	if len(seen) != 63 || seen["Small 2."] != 1 {
		t.Errorf("%d different books, want 63; Small's last on page %d, want 1", len(seen), seen["Small 2."])
	}
}

func TestGutenbergSlashMigration(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	want := map[string]string{
		"https://www.gutenberg.org/ebooks.opds":        "https://www.gutenberg.org/ebooks.opds/",
		"https://www.gutenberg.org/ebooks/205.opds":    "https://www.gutenberg.org/ebooks/205.opds",
		"https://gutenberg.org/ebooks/search.opds/":    "https://gutenberg.org/ebooks/search.opds/",
		"https://books.example.test/opds":              "https://books.example.test/opds",
		"https://www.gutenberg.org/ebooks/search.opds": "https://www.gutenberg.org/ebooks/search.opds/",
	}
	for address := range want {
		if _, err := h.store.DB.Exec(`INSERT INTO catalogues (id, name, url, username, password_enc, created_at) VALUES (?, 'c', ?, '', '', 1)`, address, address); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.store.DB.Exec("DELETE FROM bun_migrations WHERE name = '0019'"); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, h.store.DB); err != nil {
		t.Fatal(err)
	}
	list, err := h.store.catalogues(ctx)
	if err != nil || len(list) != len(want) {
		t.Fatalf("%d catalogues, %v", len(list), err)
	}
	for _, c := range list {
		if c.URL != want[c.ID] {
			t.Errorf("%s became %s", c.ID, c.URL)
		}
	}
}
