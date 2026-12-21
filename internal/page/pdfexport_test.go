package page

import (
	"bytes"
	"image"
	"testing"

	"github.com/depau/floox/internal/page/fixturegen"
	pb "github.com/depau/floox/internal/page/proto"
	"github.com/klippa-app/go-pdfium/requests"
	"golang.org/x/image/draw"
	"google.golang.org/protobuf/proto"
)

// pdfNotebook is a two-page fixture whose second page is drawn over a
// one-page ruled PDF.
func pdfNotebook(t *testing.T) (Metadata, []string, []string, Load) {
	t.Helper()
	nb := fixturegen.Notebook(3, 2)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := proto.Marshal(&pb.VirtualPageList{Proto: []*pb.VirtualPage{
		{PageId: "p1", OrderIndex: 0},
		{PageId: "p2", OrderIndex: 1, ContentType: "pdf", ContentRelativePath: "document/" + meta.UniqueID + "/bg.pdf", ContentPageId: `{"pageIndex":0}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	extra := map[string][]byte{"virtual/page/pb/v1": pages, "bg.pdf": ruledPDF(1404, 1872)}
	base := nb.Load()
	load := func(key string) ([]byte, error) {
		if b, ok := extra[key]; ok {
			return b, nil
		}
		return base(key)
	}
	keys := append(append([]string(nil), nb.Keys...), "virtual/page/pb/v1", "bg.pdf")
	if meta, err = ResolvePages(meta, keys, load); err != nil {
		t.Fatal(err)
	}
	return meta, PageIDs(meta.PageNameList), keys, load
}

// renderPDF renders every page of raw 1404 pixels wide.
func renderPDF(t *testing.T, raw []byte) []image.Image {
	t.Helper()
	inst, err := pdfInstance()
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()
	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &raw})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	n, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil {
		t.Fatal(err)
	}
	var out []image.Image
	for i := range n.PageCount {
		size, err := inst.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: doc.Document, Index: i})
		if err != nil {
			t.Fatal(err)
		}
		res, err := inst.RenderPageInPixels(&requests.RenderPageInPixels{
			Page:  requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: i}},
			Width: 1404, Height: int(1404*size.Height/size.Width + 0.5),
		})
		if err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(res.Result.RenderedImage.Bounds())
		draw.Draw(img, img.Bounds(), res.Result.RenderedImage, image.Point{}, draw.Src)
		res.Cleanup()
		out = append(out, img)
	}
	return out
}

func TestWritePDF(t *testing.T) {
	meta, ids, keys, load := pdfNotebook(t)
	if !HasPDFBackground(meta, ids, keys, load) {
		t.Fatal("PDF background not found")
	}
	for _, background := range []bool{true, false} {
		var out bytes.Buffer
		if err := WritePDF(&out, meta, ids, keys, load, background); err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out.Bytes(), []byte("%PDF-")) {
			t.Fatalf("background=%v: not a PDF", background)
		}
		pages := renderPDF(t, out.Bytes())
		if len(pages) != len(ids) {
			t.Fatalf("background=%v: %d pages, want %d", background, len(pages), len(ids))
		}
		for _, row := range rulingRows {
			if ruled := darkShare(pages[1], row) > 0.95; ruled != background {
				t.Errorf("background=%v: row %d ruled=%v", background, row, ruled)
			}
		}
		for i, id := range ids {
			// The preview of the page on plain paper: its ink only.
			pg, _, err := ShapePage(meta, id, keys, load)
			if err != nil {
				t.Fatal(err)
			}
			pg.Background = &Background{Kind: "pdf", Path: "missing.pdf"}
			plain, err := RenderImage(pg, 1404, load)
			if err != nil {
				t.Fatal(err)
			}
			ink, kept := 0, 0
			b := plain.Bounds()
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					if dark(plain, x, y) {
						ink++
						if dark(pages[i], x, y) {
							kept++
						}
					}
				}
			}
			if ink < 500 || float64(kept) < 0.9*float64(ink) {
				t.Errorf("background=%v page %d: %d of %d ink pixels in the PDF", background, i+1, kept, ink)
			}
		}
	}
}
