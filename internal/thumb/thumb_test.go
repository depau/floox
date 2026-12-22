package thumb

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"slices"
	"testing"
)

func encode(t testing.TB, img image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// noisy is a 384x512 cover whose detail PNG packs badly, as a photo's does.
func noisy(t testing.TB) []byte {
	img := image.NewGray(image.Rect(0, 0, 384, 512))
	r := rand.New(rand.NewSource(1))
	for i := range img.Pix {
		img.Pix[i] = uint8(128 + i%384/4 + r.Intn(64) - 32)
	}
	return encode(t, img)
}

func TestRenderFitsBox(t *testing.T) {
	raw := noisy(t)
	for _, c := range []struct {
		name string
		raw  []byte
		size string
		want image.Point
	}{
		{"small", raw, "small", image.Pt(304, 405)},
		{"never enlarged", raw, "large", image.Pt(384, 512)},
		{"wide", encode(t, image.NewGray(image.Rect(0, 0, 1000, 10))), "small", image.Pt(304, 3)},
		{"line", encode(t, image.NewGray(image.Rect(0, 0, 5000, 1))), "small", image.Pt(304, 1)},
	} {
		out, err := render(c.raw, sizes[c.size])
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
		if err != nil || cfg.Width != c.want.X || cfg.Height != c.want.Y {
			t.Errorf("%s: %dx%d, %v; want %v", c.name, cfg.Width, cfg.Height, err, c.want)
		}
		t.Logf("%s: %d bytes before, %d after", c.name, len(c.raw), len(out))
	}
}

func TestRenderTransparencyOnWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for y := range 40 {
		for x := range 20 {
			img.Set(x, y, color.Black)
		}
	}
	out, err := render(encode(t, img), sizes["small"])
	if err != nil {
		t.Fatal(err)
	}
	got, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if left, right := luma(got, 5, 20), luma(got, 35, 20); left > 10 || right < 245 {
		t.Fatalf("ink %d, transparent part %d", left, right)
	}
}

func luma(img image.Image, x, y int) uint8 {
	return color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y
}

func TestRenderWebP(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if _, err := render(raw, sizes["small"]); err != nil {
		t.Fatal(err)
	}
}

func TestRenderKeepsOrientation(t *testing.T) {
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, image.NewGray(image.Rect(0, 0, 1600, 1200)), nil); err != nil {
		t.Fatal(err)
	}
	// Little-endian EXIF, behind another segment, as cameras write it.
	exif := []byte("\xff\xe0\x00\x04ab\xff\xe1\x00\x22Exif\x00\x00II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00")
	raw := slices.Concat(plain.Bytes()[:2], exif, plain.Bytes()[2:])
	out, err := render(raw, sizes["small"])
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	// 304 wide once turned.
	if err != nil || cfg.Width != 405 || cfg.Height != 304 || orientation(out) != 6 {
		t.Fatalf("%dx%d turned %d, %v", cfg.Width, cfg.Height, orientation(out), err)
	}
	if next := out[2+2+int(binary.BigEndian.Uint16(out[4:])):]; next[0] != 0xff || next[1] != 0xdb {
		t.Fatalf("segment after EXIF starts %x", next[:2])
	}
	for n := range raw[:80] { // cut anywhere, it must not panic
		orientation(raw[:n])
	}
}

func TestRenderRefusesHugeAndBroken(t *testing.T) {
	huge := encode(t, image.NewGray(image.Rect(0, 0, 1, 1)))
	binary.BigEndian.PutUint32(huge[16:], 100000)
	binary.BigEndian.PutUint32(huge[20:], 100000)
	binary.BigEndian.PutUint32(huge[29:], crc32.ChecksumIEEE(huge[12:29]))
	for name, raw := range map[string][]byte{"huge": huge, "cut": noisy(t)[:2000], "text": []byte("no image")} {
		if _, err := render(raw, sizes["small"]); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

func BenchmarkRender(b *testing.B) {
	raw := noisy(b)
	for b.Loop() {
		if _, err := render(raw, sizes["small"]); err != nil {
			b.Fatal(err)
		}
	}
}
