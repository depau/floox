package page

import (
	"bytes"
	"fmt"
	"image"
	"testing"

	"github.com/depau/floox/internal/page/fixturegen"
)

// rulingRows are the image rows the synthetic PDF draws black lines on.
var rulingRows = []int{300, 700, 1100, 1500}

// ruledPDF builds a one-page PDF of w×h points with 6 pt black lines across
// rulingRows (PDF y grows upwards).
func ruledPDF(w, h int) []byte {
	var content bytes.Buffer
	content.WriteString("6 w 0 G\n")
	for _, row := range rulingRows {
		fmt.Fprintf(&content, "0 %d m %d %d l S\n", h-row, w, h-row)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents 4 0 R >>", w, h),
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", content.Len(), content.String()),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// renderWithPDF renders the fixture page with a PDF background at bg, and
// loads extra keys on top of the fixture's assets.
func renderWithPDF(t *testing.T, bg Background, extra map[string][]byte) (image.Image, *Page) {
	t.Helper()
	nb := fixturegen.Notebook(1, 1)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	base := nb.Load()
	load := func(key string) ([]byte, error) {
		if b, ok := extra[key]; ok {
			return b, nil
		}
		return base(key)
	}
	pg, _, err := ShapePage(meta, nb.PageIDs[0], nb.Keys, load)
	if err != nil {
		t.Fatal(err)
	}
	pg.Background = &bg
	img, err := RenderImage(pg, int(pg.Width), load)
	if err != nil {
		t.Fatal(err)
	}
	return img, pg
}

func dark(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return (r+g+b)/3>>8 < 160
}

// darkShare is the share of a row's pixels that are dark.
func darkShare(img image.Image, y int) float64 {
	n := 0
	w := img.Bounds().Dx()
	for x := range w {
		if dark(img, x, y) {
			n++
		}
	}
	return float64(n) / float64(w)
}

func TestPDFBackgroundUnderInk(t *testing.T) {
	pdf := ruledPDF(1404, 1872)
	// The page names a resource; the tablet stored the file with the templates.
	ruled, pg := renderWithPDF(t, Background{Kind: "pdf", Path: "resource/data/tpl.pdf"},
		map[string][]byte{"note/templateRes/tpl.pdf": pdf})
	if len(pg.Notices) != 0 {
		t.Fatalf("notices: %v", pg.Notices)
	}
	plain, pg := renderWithPDF(t, Background{Kind: "import_pdf", Path: "resource/data/missing.pdf"}, nil)
	if len(pg.Notices) != 1 {
		t.Fatalf("missing PDF: notices %v", pg.Notices)
	}
	onRuling := map[int]bool{}
	for _, row := range rulingRows {
		for y := row - 2; y <= row+2; y++ {
			onRuling[y] = true
		}
		if s := darkShare(ruled, row); s < 0.95 {
			t.Errorf("row %d: %.2f dark with the PDF background, want the ruling", row, s)
		}
		if s := darkShare(plain, row); s > 0.5 {
			t.Errorf("row %d: %.2f dark on plain paper", row, s)
		}
	}
	// Ink drawn on plain paper is still there over the PDF.
	ink, lost := 0, 0
	b := plain.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		if onRuling[y] {
			continue
		}
		for x := b.Min.X; x < b.Max.X; x++ {
			if dark(plain, x, y) {
				ink++
				if !dark(ruled, x, y) {
					lost++
				}
			}
		}
	}
	if ink < 500 || lost > 0 {
		t.Fatalf("ink pixels %d, %d hidden by the PDF background", ink, lost)
	}
}

func TestPDFBackgroundFallsBackToPaper(t *testing.T) {
	pdf := ruledPDF(1404, 1872)
	for name, c := range map[string]struct {
		bg  Background
		raw []byte
	}{
		"page index out of range": {Background{Kind: "pdf", Path: "tpl.pdf", Index: 3}, pdf},
		"garbage":                 {Background{Kind: "import_pdf", Path: "tpl.pdf"}, []byte("%PDF-1.7\nnot a pdf")},
		"not a PDF":               {Background{Kind: "pdf", Path: "tpl.pdf"}, []byte("<html>")},
	} {
		t.Run(name, func(t *testing.T) {
			img, pg := renderWithPDF(t, c.bg, map[string][]byte{"tpl.pdf": c.raw})
			if len(pg.Notices) != 1 {
				t.Fatalf("notices: %v", pg.Notices)
			}
			for _, row := range rulingRows {
				if s := darkShare(img, row); s > 0.5 {
					t.Errorf("row %d: %.2f dark, want plain paper", row, s)
				}
			}
		})
	}
}
