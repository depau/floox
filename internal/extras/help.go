package extras

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/depau/floox/internal/web"
	"github.com/yuin/goldmark"
	gmhtml "github.com/yuin/goldmark/renderer/html"
)

//go:embed all:help
var helpFS embed.FS

type article struct {
	ID, Category, Title string
	Order               int
	HTML                template.HTML
}

type category struct {
	ID, Title string
	Order     int
	Articles  []*article
}

// helpTopics holds the embedded articles, parsed once: categories by order,
// each with its articles by order. Article ids (file slugs) are unique.
var helpTopics, helpArticles = loadHelp()

func frontMatter(raw []byte) (map[string]string, []byte) {
	meta := map[string]string{}
	text := string(raw)
	if !strings.HasPrefix(text, "---\n") {
		return meta, raw
	}
	head, body, ok := strings.Cut(text[4:], "\n---\n")
	if !ok {
		head, body = strings.TrimSuffix(text[4:], "---\n"), ""
	}
	for _, line := range strings.Split(head, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			v = strings.TrimSpace(v)
			if uq, err := strconv.Unquote(v); err == nil {
				v = uq
			}
			meta[strings.TrimSpace(k)] = v
		}
	}
	return meta, []byte(body)
}

func loadHelp() ([]*category, map[string]*article) {
	md := goldmark.New(goldmark.WithRendererOptions(gmhtml.WithXHTML()))
	byID := map[string]*article{}
	var cats []*category
	dirs, err := fs.ReadDir(helpFS, "help")
	if err != nil {
		panic(err)
	}
	for _, d := range dirs {
		c := &category{ID: d.Name()}
		files, err := fs.Glob(helpFS, "help/"+d.Name()+"/*.md")
		if err != nil {
			panic(err)
		}
		for _, name := range files {
			raw, err := helpFS.ReadFile(name)
			if err != nil {
				panic(err)
			}
			meta, body := frontMatter(raw)
			order, _ := strconv.Atoi(meta["order"])
			if path.Base(name) == "_category.md" {
				c.Title, c.Order = meta["title"], order
				continue
			}
			// goldmark's default renderer drops raw HTML, leaving basic tags
			// only; XHTML output also serves the EPUB manual.
			var out bytes.Buffer
			if err = md.Convert(body, &out); err != nil {
				panic(err)
			}
			a := &article{ID: strings.TrimSuffix(path.Base(name), ".md"), Category: c.ID, Title: meta["title"], Order: order, HTML: template.HTML(out.String())}
			if byID[a.ID] != nil {
				panic(fmt.Sprintf("extras: duplicate help article %q", a.ID))
			}
			byID[a.ID] = a
			c.Articles = append(c.Articles, a)
		}
		slices.SortFunc(c.Articles, func(a, b *article) int { return a.Order - b.Order })
		cats = append(cats, c)
	}
	slices.SortFunc(cats, func(a, b *category) int { return a.Order - b.Order })
	return cats, byID
}

func findCategory(id string) *category {
	for _, c := range helpTopics {
		if c.ID == id {
			return c
		}
	}
	return nil
}

type helpData struct {
	Categories []*category
	Category   *category
	Article    *article
	Chosen     bool // the URL names the article, not just its category
}

// help renders the Help page: categories, the category's articles and the
// selected article (the first one by default).
func (s *Service) help(w http.ResponseWriter, r *http.Request) {
	data := helpData{Categories: helpTopics, Category: helpTopics[0]}
	if id := r.PathValue("category"); id != "" {
		if data.Category = findCategory(id); data.Category == nil {
			http.NotFound(w, r)
			return
		}
	}
	if slug := r.PathValue("slug"); slug != "" {
		if data.Article = helpArticles[slug]; data.Article == nil || data.Article.Category != data.Category.ID {
			http.NotFound(w, r)
			return
		}
	} else if len(data.Category.Articles) > 0 {
		data.Article = data.Category.Articles[0]
	}
	data.Chosen = r.PathValue("slug") != ""
	p := s.server.Page(r, "Help", "account", data)
	p.Crumbs = []web.Crumb{{Label: "Help"}}
	if data.Chosen {
		p.Crumbs = []web.Crumb{{Label: "Help", URL: "/help"}, {Label: data.Article.Title}}
	}
	web.Render(w, 200, "help", p)
}

func faqItem(a *article, description bool) map[string]any {
	item := map[string]any{"id": a.ID, "title": a.Title, "category": a.Category}
	if description {
		item["description"] = string(a.HTML)
	}
	return item
}

// faqCategories, faqList and faqDetail serve the launcher's FAQ from the help.
func (s *Service) faqCategories(w http.ResponseWriter, r *http.Request) {
	list := []any{}
	for _, c := range helpTopics {
		list = append(list, map[string]any{"category": c.ID, "name": c.Title, "count": len(c.Articles)})
	}
	jsonResponse(w, list)
}

func (s *Service) faqList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(page, 1)
	title, text := strings.ToLower(q.Get("title")), strings.ToLower(q.Get("text"))
	var matches []*article
	for _, c := range helpTopics {
		if cat := q.Get("category"); cat != "" && cat != c.ID {
			continue
		}
		for _, a := range c.Articles {
			if strings.Contains(strings.ToLower(a.Title), title) && strings.Contains(strings.ToLower(string(a.HTML)), text) {
				matches = append(matches, a)
			}
		}
	}
	results := []any{}
	for i := (page - 1) * limit; i < len(matches) && i < page*limit; i++ {
		results = append(results, faqItem(matches[i], false))
	}
	jsonResponse(w, map[string]any{"count": len(matches), "results": results})
}

func (s *Service) faqDetail(w http.ResponseWriter, r *http.Request) {
	a := helpArticles[r.PathValue("id")]
	if a == nil {
		failure(w, 404)
		return
	}
	jsonResponse(w, faqItem(a, true))
}
