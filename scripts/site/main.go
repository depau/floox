// Command site builds the website, https://depau.github.io/floox/, into a new directory: the home
// page in site/, the fonts and favicon the server also uses, and docs/*.md rendered through
// site/docs.tmpl. docs/README.md lists the published pages, in order. It fails on broken links.
//
// Preview, from the repository root:
//
//	d=$(mktemp -d) && go run ./scripts/site "$d/floox" && python3 -m http.server -b 127.0.0.1 -d "$d" 8000
//
// and open http://127.0.0.1:8000/floox/
package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

const repo = "https://github.com/depau/floox"

type page struct {
	Name, Title, Description string
	Body                     template.HTML
	Prev, Next               *page
}

type group struct {
	Title string
	Pages []*page
}

var md = goldmark.New(goldmark.WithExtensions(extension.GFM), goldmark.WithParserOptions(parser.WithAutoHeadingID()))

// headingIDs makes the same heading ids as GitHub, so anchors work in both places.
type headingIDs map[string]bool

func (ids headingIDs) Generate(value []byte, _ ast.NodeKind) []byte {
	base := strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r):
			return unicode.ToLower(r)
		}
		return -1
	}, strings.TrimSpace(string(value)))
	id := base
	for n := 1; ids[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	ids[id] = true
	return []byte(id)
}

func (ids headingIDs) Put(value []byte) { ids[string(value)] = true }

func parse(file string) ([]byte, ast.Node, headingIDs, error) {
	src, err := os.ReadFile(file)
	ids := headingIDs{}
	ctx := parser.NewContext(parser.WithIDs(ids))
	return src, md.Parser().Parse(text.NewReader(src), parser.WithContext(ctx)), ids, err
}

// plain returns a node's text without markup.
func plain(n ast.Node, src []byte) string {
	var b strings.Builder
	ast.Walk(n, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := n.(*ast.Text); ok && entering {
			b.Write(t.Value(src))
			if t.SoftLineBreak() {
				b.WriteByte(' ')
			}
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// navigation reads the page lists under the headings of docs/README.md.
func navigation() (groups []group, pages []*page, err error) {
	src, doc, _, err := parse("docs/README.md")
	if err != nil {
		return nil, nil, err
	}
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		list, ok := n.(*ast.List)
		if !ok {
			continue
		}
		g := group{Title: plain(list.PreviousSibling(), src)}
		for item := list.FirstChild(); item != nil; item = item.NextSibling() {
			link, ok := item.FirstChild().FirstChild().(*ast.Link)
			name, md := "", false
			if ok {
				name, md = strings.CutSuffix(string(link.Destination), ".md")
			}
			title, desc, described := strings.Cut(plain(item, src), ": ")
			if !md || !described {
				return nil, nil, fmt.Errorf("docs/README.md: %q is not \"[Title](page.md): description\"", plain(item, src))
			}
			p := &page{Name: name, Title: title, Description: strings.ToUpper(desc[:1]) + desc[1:]}
			if len(pages) > 0 {
				p.Prev = pages[len(pages)-1]
				p.Prev.Next = p
			}
			g.Pages, pages = append(g.Pages, p), append(pages, p)
		}
		groups = append(groups, g)
	}
	return groups, pages, nil
}

// rewrite points a file's relative links at the website, or at GitHub for what it doesn't publish.
// checkSite then checks the first kind.
func rewrite(file string, doc ast.Node, pages []*page) error {
	return ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		link, ok := n.(*ast.Link)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		u, err := url.Parse(string(link.Destination))
		if err != nil || u.IsAbs() {
			return ast.WalkContinue, err
		}
		target := file
		if u.Path != "" {
			target = path.Join(path.Dir(file), u.Path)
		}
		info, err := os.Stat(target)
		if err != nil {
			return ast.WalkStop, fmt.Errorf("%s: broken link %s", file, link.Destination)
		}
		if u.Fragment != "" && path.Ext(target) == ".md" {
			if _, _, ids, err := parse(target); err != nil || !ids[u.Fragment] {
				return ast.WalkStop, fmt.Errorf("%s: broken anchor %s", file, link.Destination)
			}
		}
		if slices.ContainsFunc(pages, func(p *page) bool { return "docs/"+p.Name+".md" == target }) {
			u.Path = strings.TrimSuffix(path.Base(target), ".md") + ".html"
		} else if info.IsDir() {
			u.Path = repo + "/tree/main/" + target
		} else {
			u.Path = repo + "/blob/main/" + target
		}
		link.Destination = []byte(u.Path)
		if u.Fragment != "" {
			link.Destination = []byte(u.Path + "#" + u.Fragment)
		}
		return ast.WalkContinue, nil
	})
}

var (
	alert   = regexp.MustCompile(`(?s)<blockquote>\n<p>\[!\w+\]\n(.*?)</blockquote>`)
	codeURL = regexp.MustCompile(`<code>(https?://)`)
)

func (p *page) render(pages []*page) error {
	file := "docs/" + p.Name + ".md"
	src, doc, _, err := parse(file)
	if err != nil {
		return err
	}
	if h, ok := doc.FirstChild().(*ast.Heading); !ok || h.Level != 1 || plain(h, src) != p.Title {
		return fmt.Errorf("%s: the title is not %q as in docs/README.md", file, p.Title)
	}
	var b bytes.Buffer
	if err := cmp.Or(rewrite(file, doc, pages), md.Renderer().Render(&b, src, doc)); err != nil {
		return err
	}
	if bytes.Contains(b.Bytes(), []byte("<!-- raw HTML omitted -->")) {
		return fmt.Errorf("%s: raw HTML is not supported", file)
	}
	out := alert.ReplaceAllString(b.String(), "<div class=\"callout\">\n<p>$1</div>")
	p.Body = template.HTML(codeURL.ReplaceAllString(out, `<code class="sel">$1`))
	return nil
}

var reference = regexp.MustCompile(`(?:href|src|srcset)="([^"]*)"`)

// checkSite finds links, anchors and images in the finished pages that lead nowhere.
func checkSite(out string) (err error) {
	files, _ := filepath.Glob(filepath.Join(out, "docs", "*.html"))
	for _, file := range append(files, filepath.Join(out, "index.html")) {
		body, readErr := os.ReadFile(file)
		err = errors.Join(err, readErr)
		for _, m := range reference.FindAllSubmatch(body, -1) {
			ref := html.UnescapeString(string(m[1]))
			if strings.Contains(ref, ":") {
				continue
			}
			name, anchor, _ := strings.Cut(ref, "#")
			target := file
			if name != "" {
				target = filepath.Join(filepath.Dir(file), name)
			}
			if strings.HasSuffix(name, "/") {
				target = filepath.Join(target, "index.html")
			}
			found, readErr := os.ReadFile(target)
			if readErr != nil || anchor != "" && !bytes.Contains(found, []byte(` id="`+anchor+`"`)) {
				err = errors.Join(err, fmt.Errorf("%s: broken link or image %s", file, ref))
			}
		}
	}
	return err
}

func build(out string) error {
	groups, pages, err := navigation()
	if err != nil {
		return err
	}
	tmpl, err := template.ParseFiles("site/docs.tmpl")
	if err != nil {
		return err
	}
	if err := os.Mkdir(out, 0o755); err != nil { // never writes over files
		return err
	}
	const static = "internal/web/static/"
	favicon, err := os.ReadFile(static + "favicon.svg")
	if err := cmp.Or(err,
		os.CopyFS(out, os.DirFS("site")),
		os.Remove(filepath.Join(out, "docs.tmpl")),
		os.WriteFile(filepath.Join(out, "favicon.svg"), favicon, 0o644),
		os.CopyFS(filepath.Join(out, "fonts"), os.DirFS(static+"fonts")),
		os.CopyFS(filepath.Join(out, "docs/images"), os.DirFS("docs/images")),
	); err != nil {
		return err
	}
	for _, p := range pages {
		if err := p.render(pages); err != nil {
			return err
		}
		var b bytes.Buffer
		err := tmpl.Execute(&b, struct {
			*page
			Groups []group
		}{p, groups})
		if err := cmp.Or(err, os.WriteFile(filepath.Join(out, "docs", p.Name+".html"), b.Bytes(), 0o644)); err != nil {
			return err
		}
	}
	// Not published, but their links should work too.
	for _, file := range []string{"README.md", "docs/README.md", "deploy/helm/floox/README.md"} {
		_, doc, _, err := parse(file)
		if err := cmp.Or(err, rewrite(file, doc, pages)); err != nil {
			return err
		}
	}
	return checkSite(out)
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		log.Fatal("usage: go run ./scripts/site <new output directory>")
	}
	if err := build(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
