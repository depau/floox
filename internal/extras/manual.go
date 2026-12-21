package extras

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"
)

// manualPath serves the Floox Help EPUB. The tablet stores the download under
// the URL's file name, then renames it to the entry's file name.
const manualPath = "/manual/floox-help.epub"

type manualFile struct {
	data []byte
	md5  string
	at   time.Time
}

// helpEPUB is the Help as an EPUB 3 book, built once: categories are
// chapters, articles their sections.
var helpEPUB = sync.OnceValue(func() manualFile {
	at := time.Now().UTC().Truncate(time.Second)
	data, err := buildEPUB(helpTopics, at)
	if err != nil {
		panic(err)
	}
	sum := md5.Sum(data)
	return manualFile{data, hex.EncodeToString(sum[:]), at}
})

const xhtmlHead = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="en" xml:lang="en">
<head><meta charset="UTF-8"/><title>%s</title></head>
<body>
`

func buildEPUB(cats []*category, at time.Time) ([]byte, error) {
	esc := template.HTMLEscapeString
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// mimetype comes first, stored, with no data descriptor or extra field.
	mime := []byte("application/epub+zip")
	w, err := zw.CreateRaw(&zip.FileHeader{Name: "mimetype", Method: zip.Store, CRC32: crc32.ChecksumIEEE(mime), CompressedSize64: uint64(len(mime)), UncompressedSize64: uint64(len(mime))})
	if err != nil {
		return nil, err
	}
	w.Write(mime)
	files := []struct{ name, body string }{{"META-INF/container.xml", `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>
`}}
	var manifest, spine, nav strings.Builder
	for _, c := range cats {
		href := c.ID + ".xhtml"
		fmt.Fprintf(&manifest, `<item id="c-%s" href="%s" media-type="application/xhtml+xml"/>`+"\n", c.ID, href)
		fmt.Fprintf(&spine, `<itemref idref="c-%s"/>`+"\n", c.ID)
		fmt.Fprintf(&nav, `<li><a href="%s">%s</a><ol>`, href, esc(c.Title))
		var page strings.Builder
		fmt.Fprintf(&page, xhtmlHead, esc(c.Title))
		fmt.Fprintf(&page, "<section epub:type=\"chapter\">\n<h1>%s</h1>\n", esc(c.Title))
		for _, a := range c.Articles {
			fmt.Fprintf(&nav, `<li><a href="%s#%s">%s</a></li>`, href, a.ID, esc(a.Title))
			fmt.Fprintf(&page, "<section id=\"%s\">\n<h2>%s</h2>\n%s</section>\n", a.ID, esc(a.Title), a.HTML)
		}
		nav.WriteString("</ol></li>\n")
		page.WriteString("</section>\n</body>\n</html>\n")
		files = append(files, struct{ name, body string }{"OEBPS/" + href, page.String()})
	}
	files = append(files,
		struct{ name, body string }{"OEBPS/nav.xhtml", fmt.Sprintf(xhtmlHead, "Floox Help") +
			"<nav epub:type=\"toc\" id=\"toc\">\n<h1>Floox Help</h1>\n<ol>\n" + nav.String() + "</ol>\n</nav>\n</body>\n</html>\n"},
		struct{ name, body string }{"OEBPS/content.opf", `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid" xml:lang="en">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="uid">urn:uuid:5b0e6f2c-6a0d-4f7e-9d4c-2f6c0a9e1b37</dc:identifier>
<dc:title>Floox Help</dc:title>
<dc:creator>Floox</dc:creator>
<dc:language>en</dc:language>
<meta property="dcterms:modified">` + at.Format("2006-01-02T15:04:05Z") + `</meta>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
` + manifest.String() + `</manifest>
<spine>
` + spine.String() + `</spine>
</package>
`})
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err = w.Write([]byte(f.body)); err != nil {
			return nil, err
		}
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// manualList answers the settings' User Manual list with the Floox Help EPUB.
func (s *Service) manualList(w http.ResponseWriter, r *http.Request) {
	m := helpEPUB()
	q := r.URL.Query()
	at := m.at.Format("2006-01-02T15:04:05.000Z")
	jsonResponse(w, []any{map[string]any{
		"_id": "floox-help", "__v": 0, "title": "Floox Help", "description": "",
		"type": "manual", "model": q.Get("model"), "lang": q.Get("lang"), "public": 1,
		"createdAt": at, "updatedAt": at,
		"file": map[string]any{
			"bucket": "", "key": strings.TrimPrefix(manualPath, "/"), "name": "Floox Help.epub",
			"url": strings.TrimRight(s.server.Config.PublicURL, "/") + manualPath,
		},
	}})
}

// manualDownload serves the EPUB; it holds help text only, so needs no sign-in.
func (s *Service) manualDownload(w http.ResponseWriter, r *http.Request) {
	m := helpEPUB()
	w.Header().Set("Content-Type", "application/epub+zip")
	w.Header().Set("ETag", `"`+m.md5+`"`)
	http.ServeContent(w, r, "", m.at, bytes.NewReader(m.data))
}
