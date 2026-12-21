// Derived from Aragonite Alexandria Server internal/booxpage test approach,
// Apache-2.0.
package page

import (
	"bytes"
	"image"
	"testing"

	"github.com/depau/floox/internal/page/fixturegen"
)

// TestRenderedPageHasInk guards against a silent regression to blank pages:
// the rendered image must contain non-paper pixels (ink and ruling alike,
// with ink noticeably darker than the template grey).
func TestRenderedPageHasInk(t *testing.T) {
	nb := fixturegen.Notebook(1, 1)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	pg, _, err := ShapePage(meta, nb.PageIDs[0], nb.Keys, nb.Load())
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Shapes) == 0 {
		t.Fatal("fixture page has no shapes")
	}
	var out bytes.Buffer
	if err := RenderPNG(&out, pg, 936, nb.Load()); err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(&out)
	if err != nil {
		t.Fatal(err)
	}
	ink, grey := 0, 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			v := (r + g + bl) / 3
			switch {
			case v>>8 < 160:
				ink++
			case v>>8 < 250:
				grey++
			}
		}
	}
	t.Logf("ink=%d grey=%d of %d", ink, grey, b.Dx()*b.Dy())
	if ink < 500 {
		t.Fatalf("rendered page has almost no ink: %d dark pixels", ink)
	}
	if grey < 100 {
		t.Fatalf("rendered page lacks its ruled template: %d grey pixels", grey)
	}
}
