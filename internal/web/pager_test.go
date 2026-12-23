package web

import (
	"fmt"
	"strings"
	"testing"
)

func TestPager(t *testing.T) {
	for _, tc := range []struct {
		page, pages int
		open        bool
		want        string
	}{
		{1, 1, false, "[1]"},
		{2, 3, false, "1 [2] 3"},
		{4, 7, false, "1 2 3 [4] 5 6 7"},
		{1, 20, false, "[1] 2 3 4 5 … 20"},
		{4, 20, false, "1 2 3 [4] 5 … 20"},
		{5, 20, false, "1 … 4 [5] 6 … 20"},
		{16, 20, false, "1 … 15 [16] 17 … 20"},
		{17, 20, false, "1 … 16 [17] 18 19 20"},
		{20, 20, false, "1 … 16 17 18 19 [20]"},
		{1, 2, true, "[1] 2 …"},
		{9, 10, true, "1 … 6 7 8 [9] 10 …"},
	} {
		p := Pager{Page: tc.page, Pages: tc.pages, URL: "/library", Open: tc.open}
		var got []string
		for _, l := range p.Links() {
			switch {
			case l.Number == 0:
				got = append(got, "…")
			case l.Current:
				got = append(got, fmt.Sprintf("[%d]", l.Number))
			default:
				got = append(got, fmt.Sprint(l.Number))
			}
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("page %d of %d: %s, want %s", tc.page, tc.pages, s, tc.want)
		}
		if (p.PrevURL() == "") != (tc.page == 1) || (p.NextURL() == "") != (tc.page == tc.pages) {
			t.Errorf("page %d of %d: previous %q, next %q", tc.page, tc.pages, p.PrevURL(), p.NextURL())
		}
		if (p.Jump() != nil) != (tc.pages > 7 && !tc.open) {
			t.Errorf("page %d of %d: jump %v", tc.page, tc.pages, p.Jump())
		}
	}
	p := Pager{Page: 2, Pages: 9, URL: "/books/1?bookmarks=3&highlights=2&q=a+b#highlights", Key: "highlights"}
	if p.PrevURL() != "/books/1?bookmarks=3&q=a+b#highlights" || p.NextURL() != "/books/1?bookmarks=3&highlights=3&q=a+b#highlights" {
		t.Errorf("previous %s, next %s", p.PrevURL(), p.NextURL())
	}
	if j := p.Jump(); j.Action != "/books/1#highlights" || j.Key != "highlights" || j.Hidden.Encode() != "bookmarks=3&q=a+b" {
		t.Errorf("jump %+v", j)
	}
}
