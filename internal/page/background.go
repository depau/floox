// Derived from Aragonite Alexandria Server internal/booxpage/background.go, Apache-2.0.
package page

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	pb "github.com/depau/floox/internal/page/proto"
	"github.com/fogleman/gg"
	"google.golang.org/protobuf/proto"
)

type Background struct {
	Kind, Path string
	Index      int
}

// IsDocument reports whether the background is an imported document (a PDF
// the owner writes on) rather than a template. Its own text is page content,
// so a page with no ink isn't blank when it has one.
func (b *Background) IsDocument() bool {
	return b != nil && b.Kind == "import_pdf"
}

// Virtual page metadata binds native page identity to its PDF or template.
// It is a list protobuf, not a single VirtualPage; select by identity/version.
func backgroundFor(meta Metadata, id string, keys []string, load Load) (*Background, error) {
	winner := meta.VirtualPages[id]
	for _, key := range keys {
		if meta.VirtualPages != nil {
			break
		}
		if !strings.HasPrefix(key, "virtual/page/pb/") {
			continue
		}
		raw, e := load(key)
		if e != nil {
			return nil, unavailable("virtual page metadata unavailable", e)
		}
		var list pb.VirtualPageList
		if proto.Unmarshal(raw, &list) != nil {
			return nil, fmt.Errorf("invalid virtual page metadata")
		}
		for _, v := range list.Proto {
			if v.PageId != id {
				continue
			}
			if winner == nil || v.UpdatedAt > winner.UpdatedAt {
				winner = v
			} else if v.UpdatedAt == winner.UpdatedAt && !proto.Equal(v, winner) {
				return nil, fmt.Errorf("ambiguous virtual page versions")
			}
		}
	}
	if winner == nil {
		return nil, nil
	}
	v := winner
	p := strings.TrimPrefix(v.ContentRelativePath, "document/"+meta.UniqueID+"/")
	if p != "" && (path.Clean(p) != p || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || strings.Contains(p, "\\")) {
		return nil, fmt.Errorf("invalid page background reference")
	}
	bg := &Background{Kind: v.ContentType, Path: p}
	if v.ContentType == "pdf" || v.ContentType == "import_pdf" {
		var ref struct{ PageIndex *int }
		if json.Unmarshal([]byte(v.ContentPageId), &ref) != nil || ref.PageIndex == nil || *ref.PageIndex < 0 || *ref.PageIndex > 100000 {
			return nil, fmt.Errorf("invalid PDF page reference")
		}
		bg.Index = *ref.PageIndex
	}
	return bg, nil
}

// isPDF reports whether the page is drawn over a page of a PDF.
func (b *Background) isPDF() bool {
	return b != nil && (b.Kind == "pdf" || b.Kind == "import_pdf")
}

func (b *Background) loadPDF(load Load) ([]byte, error) {
	raw, e := load(b.Path)
	if e != nil && strings.HasPrefix(b.Path, "resource/data/") {
		// PDF templates are stored with the notebook's templates, though the
		// page still names them as a resource.
		raw, e = load("note/templateRes/" + path.Base(b.Path))
	}
	return raw, e
}

// drawBackground draws the page's PDF page (on a raster canvas only) or its
// template.
func drawBackground(dc canvas, p *Page, load Load) error {
	if p.Background.isPDF() {
		g, ok := dc.(*gg.Context)
		if !ok {
			return errRaster
		}
		raw, e := p.Background.loadPDF(load)
		if e != nil {
			p.Notices = append(p.Notices, "The page PDF has not arrived; the page is drawn without its background.")
			return nil
		}
		if e = drawPDF(g, raw, p.Background.Index); e != nil {
			p.Notices = append(p.Notices, e.Error()+"; the page is drawn without its background.")
		}
		return nil
	}
	key := "template/json/" + p.PageID + ".template_json"
	if p.Background != nil {
		if p.Background.Kind != "" && p.Background.Kind != "geo_layout" {
			return fmt.Errorf("This page background type is not supported yet.")
		}
		if p.Background.Path != "" {
			key = p.Background.Path
		}
	}
	raw, e := load(key)
	if e != nil {
		return fmt.Errorf("Page template is unavailable; the background may be missing.")
	}
	// Some notebooks carry template files that are all zeros on the device
	// itself. A template is only ruling, so draw the page without it.
	if len(bytes.Trim(raw, "\x00")) == 0 {
		p.Notices = append(p.Notices, "The page template is empty on the device; the page is drawn without its background.")
		return nil
	}
	return drawTemplate(dc, raw, load)
}
