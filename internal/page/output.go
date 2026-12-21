// Derived from Aragonite Alexandria Server internal/booxpage/render.go and
// template.go, Apache-2.0.

// Package page renders BOOX notebook pages: it parses the tablet's shape
// data (shape archives, point files, page metadata and templates, all
// delivered by the journal from Sync Gateway attachments/OSS) and renders
// pages to PNG or SVG.
//
// The parse side takes exactly what the journal holds per notebook:
//
//   - meta: the notebook document's metadata JSON body (ParseMetadata), with
//     its page list and per-page dimensions; when the notebook has more than
//     500 pages or virtual/page/pb records exist, run ResolvePages first to
//     expand the page list;
//   - keys: every asset file name under the notebook, relative (e.g.
//     "shape/p1#s0#1000.zip", "point/p1#r-0-123#points",
//     "template/json/p1.template_json", "note/templateRes/…",
//     "resource/data/…");
//   - load: a function returning each key's bytes, from the blob store.
//
// ShapePage merges a page's shape archives natively (newest record per shape
// wins, equal-timestamp conflicts are refused) and returns a *Page whose
// strokes, text, geometry and images RenderPNG/RenderSVG then draw.
package page

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/fogleman/gg"
	"golang.org/x/image/draw"
)

// ParseMetadata decodes a notebook document's metadata JSON body (the
// record the journal stores for the notebook) into Metadata, ready for
// ResolvePages and ShapePage.
func ParseMetadata(raw []byte) (Metadata, error) {
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("notebook metadata is unreadable: %w", err)
	}
	return m, nil
}

// RenderPNG writes pg as a PNG of the given pixel width, scaled from the
// page's native dimensions, to w. The journal renders pages at 468 and 936
// pixels. Template backgrounds are drawn at the same scale; a page whose
// background cannot be drawn renders on plain paper with a Notice, not an
// error. Shape warnings (unsupported shape types and so on) are collected in
// pg.Issues by ShapePage and do not fail rendering.
func RenderPNG(w io.Writer, pg *Page, width int, load Load) error {
	img, err := RenderImage(pg, width, load)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

// RenderImage renders pg to an image with the given pixel width. See RenderPNG.
func RenderImage(pg *Page, width int, load Load) (image.Image, error) {
	if pg == nil || width <= 0 || width > 8192 || pg.Width < 1 || pg.Height < 1 || pg.Width > 8192 || pg.Height > 8192 {
		return nil, fmt.Errorf("invalid page or width")
	}
	scale := float64(width) / pg.Width
	height := int(pg.Height*scale + 0.5)
	if int64(width)*int64(height) > 20e6 {
		return nil, fmt.Errorf("rendered page exceeds size limit")
	}
	full, err := renderPage(pg, load)
	if err != nil {
		return nil, err
	}
	if width == int(pg.Width) && height == int(pg.Height) {
		return full, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.BiLinear.Scale(dst, dst.Bounds(), full, full.Bounds(), draw.Over, nil)
	return dst, nil
}

// renderPage draws the background then every shape in z-order onto a white
// native-size canvas. It is Preview, minus Alexandria's warning plumbing.
func renderPage(pg *Page, load Load) (image.Image, error) {
	dc := gg.NewContext(int(pg.Width), int(pg.Height))
	dc.SetRGB(1, 1, 1)
	dc.Clear()
	// A template is only ruling: a background that cannot be drawn leaves
	// plain paper, and drawBackground reports the gap in pg.Notices.
	drawBackground(dc, pg, load)
	for _, s := range pg.Shapes {
		if s.ShapeType == 6 || s.ShapeType == 16 {
			drawTextShape(dc, s)
		} else if s.ImagePath != "" {
			drawImageShape(dc, s, load)
		} else {
			renderShape(dc, s)
		}
	}
	return dc.Image(), nil
}

// RenderSVG writes the page's vector shapes as an SVG document of the given
// pixel width to w. Strokes, geometry, fills and universal shapes are
// vectorized; text boxes, images and template backgrounds are omitted (the
// PNG render carries them). The output is self-contained: no external
// references, fonts or scripts.
func RenderSVG(w io.Writer, pg *Page, width int) error {
	if pg == nil || width <= 0 || pg.Width < 1 || pg.Height < 1 {
		return fmt.Errorf("invalid page or width")
	}
	var b strings.Builder
	svgPage(&b, pg, float64(width)/pg.Width)
	_, err := io.WriteString(w, b.String())
	return err
}

func svgPage(b *strings.Builder, pg *Page, scale float64) {
	fmt.Fprintf(b, `<svg xmlns="http://www.w3.org/2000/svg" width="%s" height="%s" viewBox="0 0 %s %s">`,
		ftoa(pg.Width*scale), ftoa(math.Round(pg.Height*scale)), ftoa(pg.Width), ftoa(pg.Height))
	b.WriteString(`<rect width="100%" height="100%" fill="#ffffff"/>`)
	for _, s := range pg.Shapes {
		switch {
		case s.ShapeType == 37:
			svgFill(b, s)
		case s.ShapeType == 40:
			svgUniversal(b, s)
		case scribbleTypes[s.ShapeType]:
			svgScribble(b, s)
		case geometricTypes[s.ShapeType]:
			svgGeometric(b, s)
		}
	}
	b.WriteString("</svg>")
}

func ftoa(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func svgRGB(argb int32) (string, float64) {
	_, _, _, a := decodeARGB(argb)
	return fmt.Sprintf("#%06x", uint32(argb)&0xFFFFFF), a
}

// strokeAttrs writes stroke colour and width; width is in page units, so the
// SVG viewBox scales it with everything else.
func strokeAttrs(b *strings.Builder, s *Shape, width float64) {
	c, a := svgRGB(s.Color)
	fmt.Fprintf(b, ` stroke="%s" stroke-width="%s" stroke-linecap="round" stroke-linejoin="round"`, c, ftoa(width))
	if a < 0.999 {
		fmt.Fprintf(b, ` stroke-opacity="%.3f"`, a)
	}
}

// svgOpen writes the element's matrix transform as an SVG group, if any.
func svgOpen(b *strings.Builder, mv []float64) bool {
	if len(mv) < 6 || (mv[0] == 1 && mv[1] == 0 && mv[2] == 0 && mv[3] == 0 && mv[4] == 1 && mv[5] == 0) {
		return false
	}
	// Boox: x' = m[0]x + m[1]y + m[2]; y' = m[3]x + m[4]y + m[5].
	// SVG matrix(a b c d e f): x' = ax + cy + e; y' = bx + dy + f.
	fmt.Fprintf(b, `<g transform="matrix(%s %s %s %s %s %s)">`,
		ftoa(mv[0]), ftoa(mv[3]), ftoa(mv[1]), ftoa(mv[4]), ftoa(mv[2]), ftoa(mv[5]))
	return true
}

func svgClose(b *strings.Builder, open bool) {
	if open {
		b.WriteString("</g>")
	}
}

// avgStrokeWidth mirrors renderScribble's single-path width: the average
// pressure over the whole stroke.
func avgStrokeWidth(s *Shape) float64 {
	ps := getPenStyle(s.ShapeType)
	sum := 0.0
	for _, p := range s.Points {
		sum += float64(p.Pressure)
	}
	return pressureToWidth(sum/math.Max(float64(len(s.Points)), 1), float64(s.Thickness), ps)
}

func svgScribble(b *strings.Builder, s *Shape) {
	if len(s.Points) == 0 {
		return
	}
	if len(s.Points) == 1 {
		r := avgStrokeWidth(s) / 2
		open := svgOpen(b, s.MatrixValues)
		c, a := svgRGB(s.Color)
		fmt.Fprintf(b, `<circle cx="%s" cy="%s" r="%s" fill="%s"`, ftoa(float64(s.Points[0].X)), ftoa(float64(s.Points[0].Y)), ftoa(r), c)
		if a < 0.999 {
			fmt.Fprintf(b, ` fill-opacity="%.3f"`, a)
		}
		b.WriteString(`/>`)
		svgClose(b, open)
		return
	}
	open := svgOpen(b, s.MatrixValues)
	b.WriteString(`<path fill="none" d="M`)
	for i, p := range s.Points {
		if i > 0 {
			b.WriteByte('L')
		}
		fmt.Fprintf(b, "%s %s", ftoa(float64(p.X)), ftoa(float64(p.Y)))
	}
	b.WriteString(`"`)
	strokeAttrs(b, s, avgStrokeWidth(s))
	b.WriteString(`/>`)
	svgClose(b, open)
}

// svgFill draws the native fill shape (type 37): pairs of opposite corners.
func svgFill(b *strings.Builder, s *Shape) {
	open := svgOpen(b, s.MatrixValues)
	c, a := svgRGB(s.Color)
	for i := 0; i+1 < len(s.Points); i += 2 {
		x0, y0 := float64(s.Points[i].X), float64(s.Points[i].Y)
		x1, y1 := float64(s.Points[i+1].X), float64(s.Points[i+1].Y)
		fmt.Fprintf(b, `<rect x="%s" y="%s" width="%s" height="%s" fill="%s" stroke="%s" stroke-width="%s"`,
			ftoa(math.Min(x0, x1)), ftoa(math.Min(y0, y1)), ftoa(math.Abs(x1-x0)), ftoa(math.Abs(y1-y0)), c, c, ftoa(float64(s.Thickness)))
		if a < 0.999 {
			fmt.Fprintf(b, ` fill-opacity="%.3f"`, a)
		}
		b.WriteString(`/>`)
	}
	svgClose(b, open)
}

// svgUniversal draws a universal shape's feature paths.
func svgUniversal(b *strings.Builder, s *Shape) {
	open := svgOpen(b, s.MatrixValues)
	scale := 1.0
	if len(s.MatrixValues) == 9 {
		m := s.MatrixValues
		scale = (math.Hypot(m[0], m[3]) + math.Hypot(m[1], m[4])) / 2
	}
	for _, p := range s.Features {
		if len(p.Points) == 0 {
			continue
		}
		b.WriteString(`<path fill="none" d="M`)
		for i, v := range p.Points {
			if i > 0 {
				b.WriteByte('L')
			}
			fmt.Fprintf(b, "%s %s", ftoa(v[0]), ftoa(v[1]))
		}
		b.WriteString(`"`)
		if p.DoStroke {
			c, a := svgRGB(p.Stroke)
			fmt.Fprintf(b, ` stroke="%s" stroke-width="%s"`, c, ftoa(p.Width*scale))
			if a < 0.999 {
				fmt.Fprintf(b, ` stroke-opacity="%.3f"`, a)
			}
			if len(p.Dash) > 0 {
				fmt.Fprintf(b, ` stroke-dasharray="%s"`, ftoa(p.Dash[0]))
			}
		}
		if p.DoFill {
			c, a := svgRGB(p.Fill)
			fmt.Fprintf(b, ` fill="%s"`, c)
			if a < 0.999 {
				fmt.Fprintf(b, ` fill-opacity="%.3f"`, a)
			}
		}
		b.WriteString(`/>`)
	}
	svgClose(b, open)
}

func svgGeometric(b *strings.Builder, s *Shape) {
	if s.BoundingRect == nil {
		return
	}
	br := s.BoundingRect
	w, h := br.Right-br.Left, br.Bottom-br.Top
	open := svgOpen(b, s.MatrixValues)
	var fill string
	if s.FillColor != 0 {
		c, a := svgRGB(s.FillColor)
		fill = fmt.Sprintf(` fill="%s"`, c)
		if a < 0.999 {
			fill += fmt.Sprintf(` fill-opacity="%.3f"`, a)
		}
	} else {
		fill = ` fill="none"`
	}
	strokeAttrs(b, s, float64(s.Thickness))
	switch s.ShapeType {
	case 0: // ellipse
		fmt.Fprintf(b, `<ellipse cx="%s" cy="%s" rx="%s" ry="%s"%s`,
			ftoa(br.Left+w/2), ftoa(br.Top+h/2), ftoa(w/2), ftoa(h/2), fill)
	case 1: // rectangle
		fmt.Fprintf(b, `<rect x="%s" y="%s" width="%s" height="%s"%s`,
			ftoa(br.Left), ftoa(br.Top), ftoa(w), ftoa(h), fill)
	case 7, 28: // line, arrow
		fmt.Fprintf(b, `<line x1="%s" y1="%s" x2="%s" y2="%s"%s`,
			ftoa(br.Left), ftoa(br.Top), ftoa(br.Right), ftoa(br.Bottom), fill)
	case 8: // triangle
		fmt.Fprintf(b, `<polygon points="%s,%s %s,%s %s,%s"%s`,
			ftoa(br.Left+w/2), ftoa(br.Top), ftoa(br.Left), ftoa(br.Top+h), ftoa(br.Right), ftoa(br.Top+h), fill)
	case 24, 27: // regular polygon from pen points
		b.WriteString(`<polygon points="`)
		for i, v := range regularPolygon(s.Points, polygonSides[s.ShapeType]) {
			if i > 0 {
				b.WriteByte(' ')
			}
			fmt.Fprintf(b, "%s,%s", ftoa(v[0]), ftoa(v[1]))
		}
		b.WriteString(`"`)
		b.WriteString(fill)
	default: // fallback: bounding rect outline
		fmt.Fprintf(b, `<rect x="%s" y="%s" width="%s" height="%s"%s`,
			ftoa(br.Left), ftoa(br.Top), ftoa(w), ftoa(h), fill)
	}
	b.WriteString(`/>`)
	svgClose(b, open)
}
