package page_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/depau/floox/internal/page"
	"github.com/depau/floox/internal/page/fixturegen"
	pb "github.com/depau/floox/internal/page/proto"
	"google.golang.org/protobuf/proto"
)

func TestComplete(t *testing.T) {
	f := fixturegen.Notebook(3, 2)
	marshal := func(m proto.Message) []byte {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	w, err := z.Create("shapes")
	if err != nil {
		t.Fatal(err)
	}
	w.Write(marshal(&pb.ShapeInfoProtoList{Proto: []*pb.ShapeInfoProto{
		{UniqueId: "image", ShapeType: 19, Resource: `{"relativePath":"photo.png"}`, CreatedAt: 1, UpdatedAt: 1},
		{UniqueId: "text", ShapeType: 29, Resource: `{"relativePath":"text.html"}`, CreatedAt: 1, UpdatedAt: 1},
		{UniqueId: "erased", ShapeType: 19, ShapeStatus: 1, Resource: `{"relativePath":"erased.png"}`, CreatedAt: 1, UpdatedAt: 1},
	}}))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Assets["shape/p1#media#20000.zip"] = archive.Bytes()
	f.Assets["resource/data/photo.png"] = []byte("png")
	f.Assets["resource/data/text.html"] = []byte("<p>text</p>")
	f.Assets["bg.pdf"] = []byte("pdf")
	f.Assets["virtual/page/pb/v1"] = marshal(&pb.VirtualPageList{Proto: []*pb.VirtualPage{
		{PageId: "p1", OrderIndex: 0}, {PageId: "p2", OrderIndex: 1, ContentType: "import_pdf", ContentRelativePath: "document/fixture-3/bg.pdf", ContentPageId: `{"pageIndex":0}`},
	}})
	check := func(assets map[string][]byte) error {
		fixture := *f
		fixture.Assets = assets
		keys := slices.Sorted(maps.Keys(assets))
		meta, err := page.ParseMetadata(f.Metadata)
		if err == nil {
			meta, err = page.ResolvePages(meta, keys, fixture.Load())
		}
		if err != nil {
			t.Fatal(err)
		}
		return page.Complete(meta, page.PageIDs(meta.PageNameList), keys, fixture.Load())
	}
	if err := check(f.Assets); err != nil {
		t.Fatalf("complete notebook refused: %v", err)
	}
	var points string
	for key := range f.Assets {
		if len(key) > 9 && key[:9] == "point/p2#" {
			points = key
		}
	}
	for _, key := range []string{"resource/data/photo.png", "resource/data/text.html", "bg.pdf", points} {
		assets := maps.Clone(f.Assets)
		delete(assets, key)
		if check(assets) == nil {
			t.Errorf("not missed: %s", key)
		}
	}
	assets := maps.Clone(f.Assets)
	delete(assets, "resource/data/photo.png")
	if err := check(assets); !errors.Is(err, page.ErrUnavailable) {
		t.Errorf("missing image: %v", err)
	}
	delete(f.Assets, "template/json/p1.template_json")
	if err := check(f.Assets); err != nil {
		t.Errorf("missing ruling refused: %v", err)
	}
}
