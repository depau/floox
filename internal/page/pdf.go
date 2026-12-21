// Derived from Aragonite Alexandria Server internal/booxpage/background.go
// (drawPDF), Apache-2.0. Alexandria ran poppler's pdftoppm; Floox renders
// with PDFium compiled to WebAssembly, so the static image needs no libraries.
package page

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/fogleman/gg"
	pdfium "github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"golang.org/x/image/draw"
)

const (
	pdfInputMax       = 32 << 20
	pdfRenderDeadline = 10 * time.Second
)

var (
	pdfMu   sync.Mutex
	pdfPool pdfium.Pool
)

// pdfInstance compiles PDFium (about 2 s) on the first PDF page, then reuses
// the pool. One instance: the notes cache renders one page at a time.
func pdfInstance() (pdfium.Pdfium, error) {
	pdfMu.Lock()
	defer pdfMu.Unlock()
	if pdfPool == nil {
		p, err := webassembly.Init(webassembly.Config{
			MaxTotal: 1,
			MaxIdle:  1,
			// No host directories: documents are passed as bytes.
			FSConfig: wazero.NewFSConfig(),
			Stdout:   io.Discard,
			Stderr:   io.Discard,
			// Exception handling is what the bundled module needs (see
			// webassembly.Init); closing on context done lets Kill stop a
			// render that overruns its deadline.
			RuntimeConfig: wazero.NewRuntimeConfig().
				WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
				WithCloseOnContextDone(true),
		})
		if err != nil {
			return nil, err
		}
		pdfPool = p
	}
	return pdfPool.GetInstance(pdfRenderDeadline)
}

// drawPDF stretches page index (0-based) of raw over the whole canvas, as
// Alexandria's pdftoppm -scale-to-x/-scale-to-y did.
func drawPDF(dc *gg.Context, raw []byte, index int) error {
	if len(raw) > pdfInputMax || !bytes.HasPrefix(raw, []byte("%PDF-")) {
		return fmt.Errorf("PDF background is invalid or exceeds preview limits")
	}
	inst, err := pdfInstance()
	if err != nil {
		return fmt.Errorf("PDF renderer unavailable: %w", err)
	}
	timer := time.AfterFunc(pdfRenderDeadline, func() { inst.Kill() })
	err = renderPDFPage(inst, dc, raw, index)
	if !timer.Stop() {
		// Kill has released the instance; the pool makes a fresh one.
		return fmt.Errorf("PDF page could not be rendered within preview limits")
	}
	inst.Close()
	return err
}

func renderPDFPage(inst pdfium.Pdfium, dc *gg.Context, raw []byte, index int) error {
	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &raw})
	if err != nil {
		return fmt.Errorf("PDF background is unreadable")
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	res, err := inst.RenderPageInPixels(&requests.RenderPageInPixels{
		Page:   requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: index}},
		Width:  dc.Width(),
		Height: dc.Height(),
	})
	if err != nil {
		return fmt.Errorf("PDF page is unavailable")
	}
	// The pixels live in WebAssembly memory until Cleanup: draw them first.
	defer res.Cleanup()
	src := res.Result.RenderedImage
	dst := dc.Image().(draw.Image)
	draw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return nil
}
