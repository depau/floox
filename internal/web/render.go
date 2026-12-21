package web

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
)

type Page struct {
	Title, Static, Theme string
	Bare                 bool
	Nav                  string
	Rail                 []RailItem
	User                 *UserView
	CSRF, MCPURL         string
	Crumbs               []Crumb
	Settings             []Setting
	Flash                string
	Data                 any
}
type RailItem struct{ Key, Label, URL string }

// Setting is one entry of the settings navigation, sorted by Order.
type Setting struct {
	Label, URL     string
	Admin, Current bool
	Order          int
}
type UserView struct {
	ID, Name, Email string
	IsAdmin         bool
}
type Crumb struct{ Label, URL string }

// Trail is the breadcrumb trail above the current page.
func (p *Page) Trail() []Crumb {
	if len(p.Crumbs) == 0 {
		return nil
	}
	return p.Crumbs[:len(p.Crumbs)-1]
}

// Heading is the current page's name: the last crumb, else the title.
func (p *Page) Heading() string {
	if len(p.Crumbs) == 0 {
		return p.Title
	}
	return p.Crumbs[len(p.Crumbs)-1].Label
}
type Pager struct {
	Page, Pages      int
	PrevURL, NextURL string
}
type Cover struct{ Title, Author string }

//go:embed templates static
var assets embed.FS

var templatesOnce sync.Once
var pages map[string]*template.Template
var templatesError error

func ParseTemplates(fsys fs.FS) (map[string]*template.Template, error) {
	base, err := template.ParseFS(fsys, "templates/layout.html", "templates/partials.html")
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(fsys, "templates/pages/*.html")
	if err != nil {
		return nil, err
	}
	result := make(map[string]*template.Template, len(names))
	for _, name := range names {
		clone, err := base.Clone()
		if err != nil {
			return nil, err
		}
		clone, err = clone.ParseFS(fsys, name)
		if err != nil {
			return nil, err
		}
		result[strings.TrimSuffix(filepath.Base(name), ".html")] = clone
	}
	return result, nil
}

func Render(w http.ResponseWriter, status int, name string, p *Page) {
	templatesOnce.Do(func() { pages, templatesError = ParseTemplates(assets) })
	if templatesError != nil {
		http.Error(w, "Could not load page.", 500)
		return
	}
	page, ok := pages[name]
	if !ok {
		http.Error(w, "Page not found.", 404)
		return
	}
	var buffer bytes.Buffer
	if err := page.ExecuteTemplate(&buffer, "layout", p); err != nil {
		http.Error(w, "Could not render page.", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buffer.WriteTo(w)
}
