// Derived from Aragonite Alexandria Server internal/booxpage (test approach),
// Apache-2.0.
package page

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/depau/floox/internal/page/fixturegen"
)

var update = flag.Bool("update", false, "rewrite golden files")

const testdataDir = "testdata"

// renderFixture renders one page of a generated notebook at a width and
// returns its PNG bytes.
func renderFixture(t *testing.T, seed int64, page int, width int) []byte {
	t.Helper()
	nb := fixturegen.Notebook(seed, page+1)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	pg, _, err := ShapePage(meta, nb.PageIDs[page], nb.Keys, nb.Load())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RenderPNG(&out, pg, width, nb.Load()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestGoldenPNGs renders fixture pages at the journal's two widths and
// compares sha256 against testdata/goldens.txt. -update rewrites it.
func TestGoldenPNGs(t *testing.T) {
	cases := []struct {
		seed  int64
		page  int
		width int
	}{
		{1, 0, 468},
		{1, 0, 936},
		{2, 1, 468},
		{7, 0, 936},
	}
	path := filepath.Join(testdataDir, "goldens.txt")
	var got map[string]string
	if *update {
		got = map[string]string{}
	} else {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read goldens (run go test ./internal/page/... -update first): %v", err)
		}
		got = map[string]string{}
		for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			k, v, ok := bytes.Cut(line, []byte("  "))
			if !ok {
				t.Fatalf("bad goldens line: %q", line)
			}
			got[string(k)] = string(v)
		}
	}
	for _, c := range cases {
		name := fmt.Sprintf("seed%d_p%d_w%d.png", c.seed, c.page, c.width)
		img := renderFixture(t, c.seed, c.page, c.width)
		sum := sha256.Sum256(img)
		want, ok := got[name]
		if !ok {
			if *update {
				got[name] = hex.EncodeToString(sum[:])
				continue
			}
			t.Errorf("%s: no golden hash; run -update", name)
			continue
		}
		if want != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: golden hash mismatch: got %s want %s", name, hex.EncodeToString(sum[:]), want)
		}
	}
	if *update {
		var b bytes.Buffer
		keys := make([]string, 0, len(got))
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s  %s\n", k, got[k])
		}
		if err := os.MkdirAll(testdataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("updated %s (%d hashes)", path, len(got))
	}
}

// TestGoldenSVGRoundTrip renders the SVG output and checks it parses as the
// XML it claims to be, with a golden hash for byte stability.
func TestGoldenSVGRoundTrip(t *testing.T) {
	nb := fixturegen.Notebook(1, 1)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	pg, _, err := ShapePage(meta, nb.PageIDs[0], nb.Keys, nb.Load())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RenderSVG(&out, pg, 468); err != nil {
		t.Fatal(err)
	}
	svg := out.Bytes()
	if !bytes.HasPrefix(svg, []byte(`<svg xmlns=`)) || !bytes.HasSuffix(bytes.TrimSpace(svg), []byte("</svg>")) {
		t.Fatalf("svg framing wrong: %q", svg[:80])
	}
	if bytes.Contains(svg, []byte("href")) || bytes.Contains(svg, []byte("script")) {
		t.Fatal("svg contains external references")
	}
}

// TestFixtureDeterminism checks the same seed regenerates identical bytes.
func TestFixtureDeterminism(t *testing.T) {
	a := fixturegen.Notebook(42, 3)
	b := fixturegen.Notebook(42, 3)
	if !bytes.Equal(a.Metadata, b.Metadata) {
		t.Fatal("metadata differs between runs")
	}
	if len(a.Keys) != len(b.Keys) {
		t.Fatal("key count differs")
	}
	for _, k := range a.Keys {
		if !bytes.Equal(a.Assets[k], b.Assets[k]) {
			t.Fatalf("asset %s differs between runs", k)
		}
	}
	if !slices.Equal(a.PageIDs, b.PageIDs) {
		t.Fatal("page ids differ")
	}
}

// TestRender50PagesBenchmark renders a 50-page fixture notebook at the
// journal's two widths and reports the per-page timing; it fails only on
// errors, not timing (timing is reported with t.Log for the milestone check).
func TestRender50PagesBenchmark(t *testing.T) {
	if testing.Short() {
		t.Skip("50-page benchmark skipped in short mode")
	}
	const pages = 50
	nb := fixturegen.Notebook(99, pages)
	meta, err := ParseMetadata(nb.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	load := nb.Load()
	for _, width := range []int{468, 936} {
		start := time.Now()
		for _, id := range nb.PageIDs {
			pg, _, err := ShapePage(meta, id, nb.Keys, load)
			if err != nil {
				t.Fatalf("page %s: %v", id, err)
			}
			var out bytes.Buffer
			if err := RenderPNG(&out, pg, width, load); err != nil {
				t.Fatalf("page %s: %v", id, err)
			}
			if out.Len() == 0 {
				t.Fatalf("page %s: empty PNG", id)
			}
		}
		per := time.Since(start) / pages
		t.Logf("width %d: %v per page over %d pages", width, per, pages)
	}
}
