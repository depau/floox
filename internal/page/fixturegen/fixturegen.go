// Package fixturegen generates synthetic notebooks in the BOOX shape
// format: the same bytes the journal will hold from Sync Gateway
// attachments/OSS. Output is deterministic for a given seed.
//
// A generated notebook mirrors what the tablet writes:
//
//   - a metadata JSON record (the notebook document's body) with page list
//     and per-page dimensions, parsed by page.ParseMetadata;
//   - per page, one or more shape archives "shape/<page>#<session>#<ms>.zip"
//     holding a ShapeInfoProtoList;
//   - one V1 point file "point/<page>#<revision>#points" per pen session,
//     referenced from each stroke's RevisionId;
//   - a ruled-template JSON "template/json/<page>.template_json" so rendered
//     pages carry a background.
//
// Strokes look like handwriting: words of 2-5 wavy strokes along baselines,
// with per-point pressure variation and occasional geometric doodles.
package fixturegen

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	pb "github.com/depau/floox/internal/page/proto"
	"google.golang.org/protobuf/proto"
)

// Fixture is one synthetic notebook: its metadata record body and every
// asset file, keyed as the journal keys them. Assets is deterministic for a
// given seed; Fixture.Seed records the seed used.
type Fixture struct {
	Seed  int64
	Title string
	// Metadata is the notebook's metadata JSON record (the document body).
	Metadata []byte
	// Assets holds every file under the notebook, e.g.
	// "shape/p1#s0#1000.zip", "point/p1#r3#points",
	// "template/json/p1.template_json".
	Assets map[string][]byte
	// Keys lists every Assets key in sorted order.
	Keys []string
	// PageIDs lists the notebook's page IDs in order.
	PageIDs []string
}

// Notebook generates a synthetic notebook with the given number of pages.
// The same (seed, pages) pair always produces the same bytes.
func Notebook(seed int64, pages int) *Fixture {
	if pages < 1 {
		pages = 1
	}
	r := &rng{state: uint64(seed)}
	book := &Fixture{Seed: seed, Title: "Fixture Notebook " + strconv.FormatInt(seed, 10)}
	book.Assets = map[string][]byte{}
	for i := range pages {
		book.genPage(r, fmt.Sprintf("p%d", i+1))
		book.PageIDs = append(book.PageIDs, fmt.Sprintf("p%d", i+1))
	}
	book.writeMetadata(pages)
	for k := range book.Assets {
		book.Keys = append(book.Keys, k)
	}
	sort.Strings(book.Keys)
	return book
}

// Load returns the loader ShapePage and RenderPNG take, backed by the
// notebook's assets.
func (n *Fixture) Load() func(string) ([]byte, error) {
	return func(key string) ([]byte, error) {
		b, ok := n.Assets[key]
		if !ok {
			return nil, fmt.Errorf("fixture: %s unavailable", key)
		}
		return b, nil
	}
}

// stroke is one generated pen stroke: its shape ID and its points.
type stroke struct {
	id  string
	pts []bytePoint
}

type bytePoint struct {
	x, y     float32
	pressure int16
}

func (n *Fixture) genPage(r *rng, pageID string) {
	n.Assets["template/json/"+pageID+".template_json"] = ruledTemplate(r)
	var shapes []*pb.ShapeInfoProto
	// Each pen session writes its own archive and point file; several
	// sessions per page mirror real use (a session per writing burst).
	sessions := 1 + int(r.next()%3)
	inkColor := int32(-16777216) // black
	if r.next()%5 == 0 {
		inkColor = -16733441 // blue
	}
	penType := int32(3)
	if r.next()%2 == 0 {
		penType = 2
	}
	count := 0
	y := 90.0
	for s := range sessions {
		rev := fmt.Sprintf("r%d-%d", s, r.next())
		var session []stroke
		words := 2 + int(r.next()%4) // words per session
		for w := range words {
			x := 80 + float64(w)*260 + float64(r.next()%60)
			session = append(session, genWord(r, pageID, &count, x, y)...)
		}
		for i, st := range session {
			shapes = append(shapes, &pb.ShapeInfoProto{
				UniqueId:   st.id,
				ShapeType:  penType,
				Color:      inkColor,
				Thickness:  float32(2 + r.next()%3),
				RevisionId: rev,
				CreatedAt:  int64(1000 + s*100 + i),
				UpdatedAt:  int64(1000 + s*100 + i),
			})
		}
		// This session's strokes go in one point file, matched by shape ID.
		n.Assets["point/"+pageID+"#"+rev+"#points"] = pointFile(session)
		// The session's archive holds only its own shapes.
		list, err := proto.Marshal(&pb.ShapeInfoProtoList{Proto: shapes[len(shapes)-len(session):]})
		if err != nil {
			panic(err)
		}
		n.Assets[fmt.Sprintf("shape/%s#s%d#%d.zip", pageID, s, 1000+s*100)] = zipBytes("shapes", list)
		y += 130 // next session writes on the next ruled line
		if y > 1700 {
			break
		}
	}
	// A later whole-page rewrite repeats every shape in one archive, with a
	// later timestamp, so the merge logic sees the newest record per shape.
	list, err := proto.Marshal(&pb.ShapeInfoProtoList{Proto: shapes})
	if err != nil {
		panic(err)
	}
	n.Assets["shape/"+pageID+"#final#9999.zip"] = zipBytes("shapes", list)
}

// ruledTemplate returns a deterministic ruled-lines template JSON for a page.
func ruledTemplate(r *rng) []byte {
	spacing := 44 + float64(r.next()%8)
	t := map[string]any{
		"properties": map[string]any{
			"layoutType":   "LayoutFittedHorizontalLine",
			"pageMargins":  map[string]any{"spacing": spacing, "paddingLeft": 60, "paddingTop": 80, "paddingRight": 60, "paddingBottom": 80},
			"strokeAttr":   map[string]any{"color": -5592406, "width": 2},
			"imageAttr":    map[string]any{"relativePath": ""},
			"resourceAttr": map[string]any{},
		},
	}
	b, _ := json.Marshal(t)
	return b
}

func (n *Fixture) writeMetadata(pages int) {
	pageIDs := make([]string, pages)
	info := map[string]any{}
	for i := range pages {
		pageIDs[i] = fmt.Sprintf("p%d", i+1)
		info[pageIDs[i]] = map[string]any{"width": 1404, "height": 1872}
	}
	meta := map[string]any{
		"uniqueId":  fmt.Sprintf("fixture-%d", n.Seed),
		"title":     n.Title,
		"type":      1,
		"status":    1,
		"createdAt": 1700000000000,
		"updatedAt": 1700000000000,
		"pageNameList": map[string]any{
			"pageNameList": pageIDs,
		},
		"notePageInfo": map[string]any{
			"pageInfoMap":      info,
			"defaultPageRect":  map[string]any{"left": 0, "top": 0, "right": 1404, "bottom": 1872},
			"canvasExpandType": "DEFAULT",
		},
	}
	b, err := json.Marshal(meta)
	if err != nil {
		panic(err)
	}
	n.Metadata = b
}

// genWord returns the strokes of one handwritten "word": 2-5 short wavy
// strokes close together on a baseline.
func genWord(r *rng, pageID string, count *int, x, y float64) []stroke {
	n := 2 + int(r.next()%4)
	var out []stroke
	for i := range n {
		id := fmt.Sprintf("%s-%06d", pageID, *count)
		*count++
		out = append(out, stroke{id: id, pts: genStroke(r, x+float64(i)*38, y, 30)})
	}
	return out
}

// genStroke walks a wavy path of points along a baseline.
func genStroke(r *rng, x0, y0 float64, length float64) []bytePoint {
	n := 8 + int(r.next()%6)
	var pts []bytePoint
	trend := (float64(r.next()%100) - 50) / 8
	amp := 4 + float64(r.next()%6)
	freq := 2.0 + float64(r.next()%3)
	for i := range n {
		t := float64(i) / float64(n-1)
		x := x0 + t*length
		y := y0 + trend*t*length + amp*math.Sin(t*math.Pi*freq)*(0.4+0.6*t)
		p := int16(1200 + r.next()%2800)
		pts = append(pts, bytePoint{float32(x), float32(y), p})
	}
	return pts
}

// --- point-file and archive serialization ----------------------------------

const (
	pointHeaderSize = 76
	pointAttrSize   = 4
	tinyPointSize   = 16
	xrefEntrySize   = 44
)

// pointFile builds a V1 point file (the format parsePointFile reads) holding
// each stroke's points, keyed by the stroke's shape ID.
func pointFile(strokes []stroke) []byte {
	b := make([]byte, pointHeaderSize)
	binary.BigEndian.PutUint16(b[2:4], 1)
	var xref []byte
	for _, st := range strokes {
		block := make([]byte, pointAttrSize+len(st.pts)*tinyPointSize)
		for j, p := range st.pts {
			rec := block[pointAttrSize+j*tinyPointSize:]
			binary.BigEndian.PutUint32(rec[0:4], math.Float32bits(p.x))
			binary.BigEndian.PutUint32(rec[4:8], math.Float32bits(p.y))
			binary.BigEndian.PutUint16(rec[8:10], 0) // size
			binary.BigEndian.PutUint16(rec[10:12], uint16(p.pressure))
			binary.BigEndian.PutUint32(rec[12:16], uint32(j)) // time
		}
		entry := bytes.Repeat([]byte{' '}, xrefEntrySize)
		copy(entry, st.id)
		binary.BigEndian.PutUint32(entry[36:], uint32(len(b)))
		binary.BigEndian.PutUint32(entry[40:], uint32(len(block)))
		b = append(b, block...)
		xref = append(xref, entry...)
	}
	off := len(b)
	b = append(b, xref...)
	return binary.BigEndian.AppendUint32(b, uint32(off))
}

func zipBytes(name string, body []byte) []byte {
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	h := zip.FileHeader{Name: name, Method: zip.Store}
	h.SetModTime(time.Time{}) // zeroed: archives are byte-stable
	f, err := z.CreateHeader(&h)
	if err != nil {
		panic(err)
	}
	if _, err := f.Write(body); err != nil {
		panic(err)
	}
	if err := z.Close(); err != nil {
		panic(err)
	}
	return out.Bytes()
}

// rng is a deterministic SplitMix64 generator: a fixed seed keeps output
// stable across runs and machines.
type rng struct{ state uint64 }

func (r *rng) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}
