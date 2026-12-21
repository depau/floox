package page

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"time"

	"github.com/fogleman/gg"
	pdfium "github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/structs"
)

// pointsPerPixel sizes pages without a PDF background: the Note Air's
// 227 ppi screen, so a page prints at the tablet's own size.
const pointsPerPixel = 72.0 / 227

// HasPDFBackground reports whether any of the pages is drawn over a PDF page.
func HasPDFBackground(meta Metadata, ids, keys []string, load Load) bool {
	for _, id := range ids {
		if bg, _ := backgroundFor(meta, id, keys, load); bg.isPDF() {
			return true
		}
	}
	return false
}

// WritePDF writes the notebook pages ids as one PDF. Ink, fills and shapes
// become vector paths; text boxes, images and templates are placed as
// images. With background, PDF backgrounds are imported as their own vector
// pages and templates drawn; without it every page is plain paper. Pages
// are shaped one at a time. WritePDF holds the PDFium instance throughout:
// callers serialise it with page rendering.
func WritePDF(w io.Writer, meta Metadata, ids, keys []string, load Load, background bool) error {
	inst, err := pdfInstance()
	if err != nil {
		return fmt.Errorf("PDF renderer unavailable: %w", err)
	}
	// Each page gets the preview's deadline; Kill stops a page that overruns.
	timer := time.AfterFunc(pdfRenderDeadline, func() { inst.Kill() })
	err = writePDF(inst, func() { timer.Reset(pdfRenderDeadline) }, w, meta, ids, keys, load, background)
	if !timer.Stop() {
		return fmt.Errorf("notebook PDF could not be written within limits")
	}
	inst.Close()
	return err
}

func writePDF(inst pdfium.Pdfium, tick func(), w io.Writer, meta Metadata, ids, keys []string, load Load, background bool) error {
	doc, err := inst.FPDF_CreateNewDocument(&requests.FPDF_CreateNewDocument{})
	if err != nil {
		return err
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	// at[i] is the output index of notebook page i, -1 until it exists.
	at := make([]int, len(ids))
	for i := range at {
		at[i] = -1
	}
	count := 0
	if background {
		if count, err = importBackgrounds(inst, doc.Document, meta, ids, keys, load, at); err != nil {
			return err
		}
	}
	for i, id := range ids {
		tick()
		pg, _, err := ShapePage(meta, id, keys, load)
		if err != nil {
			return err
		}
		c := &pdfCanvas{inst: inst, doc: doc.Document, w: int(pg.Width), h: int(pg.Height), pen: pen{a: 1, width: 1, cap: gg.LineCapRound, join: gg.LineJoinRound, sx: 1, sy: 1}}
		var ref references.FPDF_PAGE
		if at[i] >= 0 {
			p, err := inst.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: doc.Document, Index: at[i]})
			if err != nil {
				return err
			}
			ref = p.Page
			c.page = requests.Page{ByReference: &ref}
			if c.m, err = deviceToPage(inst, c.page, pg.Width, pg.Height); err != nil {
				return err
			}
		} else {
			k := pointsPerPixel
			p, err := inst.FPDFPage_New(&requests.FPDFPage_New{Document: doc.Document, PageIndex: count, Width: pg.Width * k, Height: pg.Height * k})
			if err != nil {
				return err
			}
			ref = p.Page
			c.page = requests.Page{ByReference: &ref}
			c.m = affine{k, 0, 0, -k, 0, pg.Height * k}
			at[i] = count
			count++
		}
		c.scale = math.Sqrt(math.Abs(c.m.a*c.m.d - c.m.b*c.m.c))
		c.draw(pg, load, background && !pg.Background.isPDF())
		if c.err == nil {
			_, c.err = inst.FPDFPage_GenerateContent(&requests.FPDFPage_GenerateContent{Page: c.page})
		}
		inst.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: ref})
		if c.err != nil {
			return c.err
		}
	}
	for i, n := range at {
		if n != i {
			if _, err = inst.FPDF_MovePages(&requests.FPDF_MovePages{Document: doc.Document, PageIndices: at, DestPageIndex: 0}); err != nil {
				return err
			}
			break
		}
	}
	tick()
	_, err = inst.FPDF_SaveAsCopy(&requests.FPDF_SaveAsCopy{Document: doc.Document, Flags: requests.SaveFlagNoIncremental, FileWriter: w})
	return err
}

// importBackgrounds appends the PDF pages the notebook pages are drawn over,
// one import per PDF so the pages share its fonts and images, and records
// where each landed in at. A PDF that is missing or unreadable leaves its
// pages on plain paper, as the preview does.
func importBackgrounds(inst pdfium.Pdfium, dst references.FPDF_DOCUMENT, meta Metadata, ids, keys []string, load Load, at []int) (int, error) {
	type use struct {
		bg    *Background
		pages []int
	}
	var order []string
	uses := map[string]*use{}
	for i, id := range ids {
		bg, _ := backgroundFor(meta, id, keys, load)
		if !bg.isPDF() {
			continue
		}
		u := uses[bg.Path]
		if u == nil {
			u = &use{bg: bg}
			uses[bg.Path] = u
			order = append(order, bg.Path)
		}
		u.pages = append(u.pages, i)
	}
	count := 0
	for _, p := range order {
		u := uses[p]
		raw, err := u.bg.loadPDF(load)
		if err != nil || len(raw) > pdfInputMax || !bytes.HasPrefix(raw, []byte("%PDF-")) {
			continue
		}
		src, err := inst.OpenDocument(&requests.OpenDocument{File: &raw})
		if err != nil {
			continue
		}
		n, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: src.Document})
		var indices, pages []int
		for _, i := range u.pages {
			bg, _ := backgroundFor(meta, ids[i], keys, load)
			if err == nil && bg.Index < n.PageCount {
				indices, pages = append(indices, bg.Index), append(pages, i)
			}
		}
		if len(indices) > 0 {
			if _, err = inst.FPDF_ImportPagesByIndex(&requests.FPDF_ImportPagesByIndex{Source: src.Document, Destination: dst, PageIndices: indices, Index: count}); err != nil {
				inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: src.Document})
				return 0, err
			}
			for _, i := range pages {
				at[i] = count
				count++
			}
		}
		inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: src.Document})
	}
	return count, nil
}

// deviceToPage maps notebook coordinates onto an imported page the way the
// preview stretches the PDF page over the canvas (crop box and rotation
// included).
func deviceToPage(inst pdfium.Pdfium, page requests.Page, w, h float64) (affine, error) {
	sx, sy := int(math.Round(w)), int(math.Round(h))
	var p [3][2]float64
	for i, d := range [3][2]int{{0, 0}, {sx, 0}, {0, sy}} {
		r, err := inst.FPDF_DeviceToPage(&requests.FPDF_DeviceToPage{Page: page, SizeX: sx, SizeY: sy, Rotate: enums.FPDF_PAGE_ROTATION_NONE, DeviceX: d[0], DeviceY: d[1]})
		if err != nil {
			return affine{}, err
		}
		p[i] = [2]float64{r.PageX, r.PageY}
	}
	return affine{(p[1][0] - p[0][0]) / w, (p[1][1] - p[0][1]) / w, (p[2][0] - p[0][0]) / h, (p[2][1] - p[0][1]) / h, p[0][0], p[0][1]}, nil
}

// affine maps x, y to a*x + c*y + e, b*x + d*y + f, as a PDF matrix does.
type affine struct{ a, b, c, d, e, f float64 }

func (m affine) apply(x, y float64) (float32, float32) {
	return float32(m.a*x + m.c*y + m.e), float32(m.b*x + m.d*y + m.f)
}

type pen struct {
	r, g, b, a, width float64
	sx, sy            float64 // Scale: points only, as gg strokes in device units
	cap               gg.LineCap
	join              gg.LineJoin
	dash              []float64
}

type pathOp struct {
	kind byte // M, L, C or Z
	p    [6]float64
}

// pdfCanvas records gg-style paths in notebook coordinates and adds each
// filled or stroked path to the page as one path object.
type pdfCanvas struct {
	inst         pdfium.Pdfium
	doc          references.FPDF_DOCUMENT
	page         requests.Page
	w, h         int
	m            affine
	scale        float64 // widths: the map's mean scale
	pen          pen
	stack        []pen
	ops          []pathOp
	current      bool
	x, y, sx, sy float64 // current point and subpath start
	blend        enums.PDF_BLEND_MODE
	err          error
}

func (c *pdfCanvas) check(_ any, err error) {
	if c.err == nil {
		c.err = err
	}
}

// draw adds the page's content in z-order. Runs of text boxes and images,
// and SVG or image templates, are rasterised at the page's native size and
// placed cropped to what they cover.
func (c *pdfCanvas) draw(pg *Page, load Load, template bool) {
	var layer *gg.Context
	fresh := func() *gg.Context {
		if layer == nil {
			layer = gg.NewContext(int(pg.Width), int(pg.Height))
		} else {
			layer.SetRGBA(0, 0, 0, 0)
			layer.Clear()
		}
		return layer
	}
	pending := false
	if template && errors.Is(drawBackground(c, pg, load), errRaster) && drawBackground(fresh(), pg, load) == nil {
		c.image(layer.Image().(*image.RGBA))
	}
	for _, s := range pg.Shapes {
		if c.err != nil {
			return
		}
		if s.ShapeType == 6 || s.ShapeType == 16 || s.ImagePath != "" {
			if !pending {
				fresh()
				pending = true
			}
			if s.ImagePath != "" {
				drawImageShape(layer, s, load)
			} else {
				drawTextShape(layer, s)
			}
			continue
		}
		if pending {
			c.image(layer.Image().(*image.RGBA))
			pending = false
		}
		if s.ShapeType == shapeMarker && s.UnderContent {
			// The preview's darken blend, as a PDF blend mode.
			opaque := *s
			opaque.UnderContent = false
			c.blend = enums.PDF_BLEND_MODE_DARKEN
			renderScribble(c, &opaque)
			c.blend = ""
		} else {
			drawShape(c, s)
		}
	}
	if pending {
		c.image(layer.Image().(*image.RGBA))
	}
}

// image places the covered part of a transparent native-size layer.
func (c *pdfCanvas) image(img *image.RGBA) {
	if c.err != nil {
		return
	}
	b := img.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row := img.Pix[img.PixOffset(b.Min.X, y):img.PixOffset(b.Max.X, y)]
		for x := 3; x < len(row); x += 4 {
			if row[x] != 0 {
				px := b.Min.X + x/4
				box.Min.X, box.Max.X = min(box.Min.X, px), max(box.Max.X, px+1)
				box.Min.Y, box.Max.Y = min(box.Min.Y, y), y+1
			}
		}
	}
	if box.Empty() {
		return
	}
	bm, err := c.inst.FPDFBitmap_Create(&requests.FPDFBitmap_Create{Width: box.Dx(), Height: box.Dy(), Alpha: 1})
	if err != nil {
		c.err = err
		return
	}
	defer c.inst.FPDFBitmap_Destroy(&requests.FPDFBitmap_Destroy{Bitmap: bm.Bitmap})
	buf, err := c.inst.FPDFBitmap_GetBuffer(&requests.FPDFBitmap_GetBuffer{Bitmap: bm.Bitmap})
	if err != nil {
		c.err = err
		return
	}
	stride := len(buf.Buffer) / box.Dy()
	for y := range box.Dy() {
		src := img.Pix[img.PixOffset(box.Min.X, box.Min.Y+y):]
		dst := buf.Buffer[y*stride:]
		for x := range box.Dx() {
			r, g, bl, a := src[x*4], src[x*4+1], src[x*4+2], src[x*4+3]
			if a != 0 && a != 255 { // gg is premultiplied, PDFium's BGRA is not
				r, g, bl = uint8(uint32(r)*255/uint32(a)), uint8(uint32(g)*255/uint32(a)), uint8(uint32(bl)*255/uint32(a))
			}
			dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = bl, g, r, a
		}
	}
	obj, err := c.inst.FPDFPageObj_NewImageObj(&requests.FPDFPageObj_NewImageObj{Document: c.doc})
	if err != nil {
		c.err = err
		return
	}
	c.check(c.inst.FPDFImageObj_SetBitmap(&requests.FPDFImageObj_SetBitmap{ImageObject: obj.PageObject, Bitmap: bm.Bitmap}))
	// The image's unit square: origin at the box's bottom left.
	x0, y0, x1, y1 := float64(box.Min.X), float64(box.Min.Y), float64(box.Max.X), float64(box.Max.Y)
	ox, oy := c.m.apply(x0, y1)
	ax, ay := c.m.apply(x1, y1)
	cx, cy := c.m.apply(x0, y0)
	c.check(c.inst.FPDFImageObj_SetMatrix(&requests.FPDFImageObj_SetMatrix{ImageObject: obj.PageObject, Transform: structs.FPDF_FS_MATRIX{A: ax - ox, B: ay - oy, C: cx - ox, D: cy - oy, E: ox, F: oy}}))
	c.check(c.inst.FPDFPage_InsertObject(&requests.FPDFPage_InsertObject{Page: c.page, PageObject: obj.PageObject}))
}

func (c *pdfCanvas) Width() int                      { return c.w }
func (c *pdfCanvas) Height() int                     { return c.h }
func (c *pdfCanvas) Scale(x, y float64)              { c.pen.sx, c.pen.sy = c.pen.sx*x, c.pen.sy*y }
func (c *pdfCanvas) SetRGB(r, g, b float64)          { c.SetRGBA(r, g, b, 1) }
func (c *pdfCanvas) SetRGBA(r, g, b, a float64)      { c.pen.r, c.pen.g, c.pen.b, c.pen.a = r, g, b, a }
func (c *pdfCanvas) SetLineWidth(w float64)          { c.pen.width = w }
func (c *pdfCanvas) SetLineCap(v gg.LineCap)         { c.pen.cap = v }
func (c *pdfCanvas) SetLineJoin(v gg.LineJoin)       { c.pen.join = v }
func (c *pdfCanvas) SetDash(dashes ...float64)       { c.pen.dash = dashes }
func (c *pdfCanvas) Push()                           { c.stack = append(c.stack, c.pen) }
func (c *pdfCanvas) DrawLine(x1, y1, x2, y2 float64) { c.MoveTo(x1, y1); c.LineTo(x2, y2) }
func (c *pdfCanvas) Pop() {
	c.pen, c.stack = c.stack[len(c.stack)-1], c.stack[:len(c.stack)-1]
}
func (c *pdfCanvas) DrawRectangle(x, y, w, h float64) {
	c.MoveTo(x, y)
	c.LineTo(x+w, y)
	c.LineTo(x+w, y+h)
	c.LineTo(x, y+h)
	c.ClosePath()
}

// MoveTo, LineTo and cubic record points in page units, after Scale.
func (c *pdfCanvas) MoveTo(x, y float64) {
	x, y = x*c.pen.sx, y*c.pen.sy
	c.ops = append(c.ops, pathOp{kind: 'M', p: [6]float64{x, y}})
	c.current, c.x, c.y, c.sx, c.sy = true, x, y, x, y
}
func (c *pdfCanvas) LineTo(x, y float64) {
	if !c.current {
		c.MoveTo(x, y)
		return
	}
	x, y = x*c.pen.sx, y*c.pen.sy
	c.ops = append(c.ops, pathOp{kind: 'L', p: [6]float64{x, y}})
	c.x, c.y = x, y
}
func (c *pdfCanvas) cubic(x1, y1, x2, y2, x3, y3 float64) {
	sx, sy := c.pen.sx, c.pen.sy
	c.ops = append(c.ops, pathOp{kind: 'C', p: [6]float64{x1 * sx, y1 * sy, x2 * sx, y2 * sy, x3 * sx, y3 * sy}})
	c.x, c.y = x3*sx, y3*sy
}
func (c *pdfCanvas) QuadraticTo(x1, y1, x2, y2 float64) {
	if !c.current {
		c.MoveTo(x1, y1)
	}
	// The current point is already scaled; the control points not yet.
	px, py := c.x/c.pen.sx, c.y/c.pen.sy
	c.cubic(px+2.0/3*(x1-px), py+2.0/3*(y1-py), x2+2.0/3*(x1-x2), y2+2.0/3*(y1-y2), x2, y2)
}
func (c *pdfCanvas) ClosePath() {
	if c.current {
		c.ops = append(c.ops, pathOp{kind: 'Z'})
		c.x, c.y = c.sx, c.sy
	}
}
func (c *pdfCanvas) ClearPath() { c.ops, c.current = c.ops[:0], false }
func (c *pdfCanvas) DrawCircle(x, y, r float64) {
	const k = 0.5522847498 // cubic approximation of a quarter circle
	c.MoveTo(x+r, y)
	c.cubic(x+r, y+k*r, x+k*r, y+r, x, y+r)
	c.cubic(x-k*r, y+r, x-r, y+k*r, x-r, y)
	c.cubic(x-r, y-k*r, x-k*r, y-r, x, y-r)
	c.cubic(x+k*r, y-r, x+r, y-k*r, x+r, y)
	c.ClosePath()
}
func (c *pdfCanvas) Stroke()       { c.emit(false, true); c.ClearPath() }
func (c *pdfCanvas) Fill()         { c.emit(true, false); c.ClearPath() }
func (c *pdfCanvas) FillPreserve() { c.emit(true, false) }

func (c *pdfCanvas) emit(fill, stroke bool) {
	if c.err != nil || len(c.ops) == 0 {
		return
	}
	x, y := c.m.apply(c.ops[0].p[0], c.ops[0].p[1])
	path, err := c.inst.FPDFPageObj_CreateNewPath(&requests.FPDFPageObj_CreateNewPath{X: x, Y: y})
	if err != nil {
		c.err = err
		return
	}
	o := path.PageObject
	for _, op := range c.ops[1:] {
		switch op.kind {
		case 'M':
			x, y := c.m.apply(op.p[0], op.p[1])
			c.check(c.inst.FPDFPath_MoveTo(&requests.FPDFPath_MoveTo{PageObject: o, X: x, Y: y}))
		case 'L':
			x, y := c.m.apply(op.p[0], op.p[1])
			c.check(c.inst.FPDFPath_LineTo(&requests.FPDFPath_LineTo{PageObject: o, X: x, Y: y}))
		case 'C':
			x1, y1 := c.m.apply(op.p[0], op.p[1])
			x2, y2 := c.m.apply(op.p[2], op.p[3])
			x3, y3 := c.m.apply(op.p[4], op.p[5])
			c.check(c.inst.FPDFPath_BezierTo(&requests.FPDFPath_BezierTo{PageObject: o, X1: x1, Y1: y1, X2: x2, Y2: y2, X3: x3, Y3: y3}))
		case 'Z':
			c.check(c.inst.FPDFPath_Close(&requests.FPDFPath_Close{PageObject: o}))
		}
	}
	color := structs.FPDF_COLOR{R: uint(c.pen.r*255 + 0.5), G: uint(c.pen.g*255 + 0.5), B: uint(c.pen.b*255 + 0.5), A: uint(c.pen.a*255 + 0.5)}
	mode := enums.FPDF_FILLMODE_NONE
	if fill {
		mode = enums.FPDF_FILLMODE_WINDING
		c.check(c.inst.FPDFPageObj_SetFillColor(&requests.FPDFPageObj_SetFillColor{PageObject: o, FillColor: color}))
	}
	c.check(c.inst.FPDFPath_SetDrawMode(&requests.FPDFPath_SetDrawMode{PageObject: o, FillMode: mode, Stroke: stroke}))
	if stroke {
		c.check(c.inst.FPDFPageObj_SetStrokeColor(&requests.FPDFPageObj_SetStrokeColor{PageObject: o, StrokeColor: color}))
		c.check(c.inst.FPDFPageObj_SetStrokeWidth(&requests.FPDFPageObj_SetStrokeWidth{PageObject: o, StrokeWidth: float32(c.pen.width * c.scale)}))
		lineCap := map[gg.LineCap]enums.FPDF_LINECAP{gg.LineCapButt: enums.FPDF_LINECAP_BUTT, gg.LineCapRound: enums.FPDF_LINECAP_ROUND, gg.LineCapSquare: enums.FPDF_LINECAP_PROJECTING_SQUAR}[c.pen.cap]
		c.check(c.inst.FPDFPageObj_SetLineCap(&requests.FPDFPageObj_SetLineCap{PageObject: o, LineCap: lineCap}))
		join := map[gg.LineJoin]enums.FPDF_LINEJOIN{gg.LineJoinRound: enums.FPDF_LINEJOIN_ROUND, gg.LineJoinBevel: enums.FPDF_LINEJOIN_BEVEL}[c.pen.join]
		c.check(c.inst.FPDFPageObj_SetLineJoin(&requests.FPDFPageObj_SetLineJoin{PageObject: o, LineJoin: join}))
		if len(c.pen.dash) > 0 {
			dash := make([]float32, len(c.pen.dash))
			for i, d := range c.pen.dash {
				dash[i] = float32(d * c.scale)
			}
			c.check(c.inst.FPDFPageObj_SetDashArray(&requests.FPDFPageObj_SetDashArray{PageObject: o, DashArray: dash}))
		}
	}
	if c.blend != "" {
		c.check(c.inst.FPDFPageObj_SetBlendMode(&requests.FPDFPageObj_SetBlendMode{PageObject: o, BlendMode: c.blend}))
	}
	c.check(c.inst.FPDFPage_InsertObject(&requests.FPDFPage_InsertObject{Page: c.page, PageObject: o}))
}
