package store

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/depau/floox/internal/config"
)

func TestFixedCatalogues(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	c := newCatalog(t)
	if _, err := h.store.DB.NewRaw("UPDATE users SET is_admin = TRUE").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	address := c.URL + "/opds?key=k3y"
	save := url.Values{"csrf": {h.csrf}, "action": {"save"}, "name": {"By hand"}, "url": {address}, "username": {"reader"}, "password": {"opds-secret"}}
	if w := h.do("POST", "/settings/catalogues", save, h.cookie); w.Code != 303 {
		t.Fatalf("save: %d", w.Code)
	}
	var byHand Catalogue
	if err := h.store.DB.NewSelect().Model(&byHand).Scan(ctx); err != nil {
		t.Fatal(err)
	}
	h.do("GET", "/store?full=1", nil, h.cookie)
	book, err := h.store.Add(ctx, h.userID, entryID(byHand.ID, "urn:walden"), 0)
	if err != nil {
		t.Fatal(err)
	}

	// The same catalogue from the environment replaces it and keeps its books.
	h.store.setFixed(ctx, []config.Catalogue{{ID: "env-zl", Name: "Zed", URL: address, Username: "reader", Password: "opds-secret"}})
	if list, err := h.store.catalogues(ctx); err != nil || len(list) != 1 || list[0].ID != "env-zl" || !list[0].Fixed {
		t.Fatalf("catalogues %+v %v", list, err)
	}
	if err := h.devices.Objects.Delete(ctx, copyPrefix+book.DocID); err != nil {
		t.Fatal(err)
	}
	r, err := h.devices.Open(ctx, h.userID, book.OssKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); string(got) != string(c.book) {
		t.Fatalf("book from the new catalogue: %d bytes", len(got))
	}
	r.Close()

	// The admin sees it without its URL, and can't change it.
	page := h.do("GET", "/settings/catalogues?edit=env-zl", nil, h.cookie).Body.String()
	if !strings.Contains(page, "Set by the server") || !strings.Contains(page, strings.TrimPrefix(c.URL, "http://")) || strings.Contains(page, "k3y") || strings.Contains(page, `value="delete"`) {
		t.Fatalf("page: %s", page)
	}
	for _, action := range []string{"save", "delete"} {
		form := url.Values{"csrf": {h.csrf}, "action": {action}, "id": {"env-zl"}, "name": {"Mine"}, "url": {"https://other.test"}}
		if w := h.do("POST", "/settings/catalogues", form, h.cookie); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", action, w.Code)
		}
	}
	if w := h.do("POST", "/settings/catalogues", save, h.cookie); w.Code != 400 {
		t.Errorf("added twice: %d", w.Code)
	}
	if w := h.do("GET", "/store?full=1", nil, h.cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "Zed") || !strings.Contains(w.Body.String(), "Walden") {
		t.Errorf("Store without the fixed catalogue: %d", w.Code)
	}
}
