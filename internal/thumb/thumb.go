// Package thumb serves small JPEG previews of a user's stored images to
// browsers, and the caching headers that go with them.
package thumb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/depau/floox/internal/blob"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxBytes  = 32 << 20
	maxPixels = 16 << 20
	quality   = 82
)

// sizes are the boxes a preview fits in: a grid cell at 2x, and the book page
// cover (or a wider grid cell) at 2x.
var sizes = map[string]image.Point{"small": {X: 304, Y: 456}, "large": {X: 608, Y: 912}}

// slots bounds the memory decoded originals take.
var slots = make(chan struct{}, 2)

// Image is a stored image its signed-in owner asked for. Version is the hash
// of its content.
type Image struct {
	UserID, Version, ContentType string
	Open                         func(context.Context) (io.ReadCloser, error)
}

// ponytail: the preview of a replaced cover stays until the account goes;
// sweep files no objects row names if they ever add up.
func store(dataDir string) blob.Store {
	return blob.NewLocal(filepath.Join(dataDir, "cache", "thumbs"))
}

func key(userID, version, size string) string { return userID + "/" + version + "@" + size + ".jpg" }

// NotModified sets the caching headers for content of the given version, and
// reports whether it answered 304. Only a URL whose v names the version is
// cached for good. Call it after checking that the user owns the content.
func NotModified(w http.ResponseWriter, r *http.Request, version, size string) bool {
	h := w.Header()
	h.Add("Vary", "Cookie")
	h.Set("Cache-Control", "private, no-cache")
	if v := r.URL.Query().Get("v"); len(v) >= 16 && strings.HasPrefix(version, v) {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	etag := `"` + version + size + `"`
	h.Set("ETag", etag)
	if strings.Contains(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}

// Serve answers with the preview of img in the size the query asks for, or
// with the original when it can't be decoded.
func Serve(w http.ResponseWriter, r *http.Request, dataDir string, img Image) {
	size := r.URL.Query().Get("size")
	if _, ok := sizes[size]; !ok {
		size = "small"
	}
	if NotModified(w, r, img.Version, size) {
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	raw, err := preview(r.Context(), dataDir, img, size)
	if err == nil {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(raw)
		return
	}
	w.Header().Del("ETag")
	body, err := img.Open(r.Context())
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Could not load the image.", 500)
		return
	}
	defer body.Close()
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Type", img.ContentType)
	io.Copy(w, body)
}

// Delete drops the kept previews of a deleted image.
func Delete(ctx context.Context, dataDir, userID, version string) error {
	var errs []error
	for size := range sizes {
		errs = append(errs, store(dataDir).Delete(ctx, key(userID, version, size)))
	}
	return errors.Join(errs...)
}

// preview returns the kept JPEG, or makes and keeps it.
func preview(ctx context.Context, dataDir string, img Image, size string) ([]byte, error) {
	files, name := store(dataDir), key(img.UserID, img.Version, size)
	if raw, err := read(ctx, files, name); err == nil {
		return raw, nil
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// Another request may have made it meanwhile.
	if raw, err := read(ctx, files, name); err == nil {
		return raw, nil
	}
	body, err := img.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBytes {
		return nil, errors.New("thumb: image too large")
	}
	if raw, err = render(raw, sizes[size]); err != nil {
		return nil, err
	}
	if _, err := files.Put(ctx, name, bytes.NewReader(raw)); err != nil {
		slog.Warn("could not keep a preview", "error", err)
	}
	return raw, nil
}

func read(ctx context.Context, files blob.Store, name string) ([]byte, error) {
	f, err := files.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err == nil && len(raw) == 0 { // cut short by a power loss
		err = io.ErrUnexpectedEOF
	}
	return raw, err
}

// render scales an image down to fit box, on white.
func render(raw []byte, box image.Point) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxPixels/cfg.Height {
		return nil, errors.New("thumb: image dimensions out of range")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	turn := orientation(raw)
	if turn >= 5 { // shown on its side
		box.X, box.Y = box.Y, box.X
	}
	width, height := float64(cfg.Width), float64(cfg.Height)
	scale := min(1, float64(box.X)/width, float64(box.Y)/height)
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(math.Round(width*scale))), max(1, int(math.Round(height*scale)))))
	draw.Draw(dst, dst.Rect, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Rect, src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	if turn == 1 {
		return out.Bytes(), nil
	}
	// The browser turns the preview as it turns the original: an EXIF segment
	// with only the orientation follows the start marker.
	exif := []byte("\xff\xe1\x00\x22Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	exif[29] = turn
	return slices.Concat(out.Bytes()[:2], exif, out.Bytes()[2:]), nil
}

// orientation reads a JPEG's EXIF orientation: 1 (upright) to 8.
func orientation(raw []byte) byte {
	if !bytes.HasPrefix(raw, []byte("\xff\xd8")) {
		return 1
	}
	for raw = raw[2:]; len(raw) >= 4 && raw[0] == 0xff && raw[1] != 0xda; {
		n := 2 + int(binary.BigEndian.Uint16(raw[2:]))
		if n < 4 || n > len(raw) {
			break
		}
		tiff, ok := bytes.CutPrefix(raw[4:n], []byte("Exif\x00\x00"))
		if raw[1] != 0xe1 || !ok || len(tiff) < 8 {
			raw = raw[n:]
			continue
		}
		var order binary.ByteOrder = binary.BigEndian
		if tiff[0] == 'I' {
			order = binary.LittleEndian
		}
		at := int64(order.Uint32(tiff[4:])) + 2 // past the entry count
		for ; at+12 <= int64(len(tiff)); at += 12 {
			if order.Uint16(tiff[at:]) == 0x0112 {
				if v := order.Uint16(tiff[at+8:]); v >= 1 && v <= 8 {
					return byte(v)
				}
				break
			}
		}
		break
	}
	return 1
}
