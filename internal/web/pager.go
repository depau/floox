package web

import (
	"net/url"
	"strconv"
)

// Pager links the pages of a list. URL is the list's own address, with its
// filters; Key is the query parameter of the page number, "page" when empty.
type Pager struct {
	Page, Pages int
	URL, Key    string
	// Open means there may be more pages than the Pages known so far.
	Open bool
}

// PageLink is a page number, or a gap between two when Number is 0.
type PageLink struct {
	Number  int
	URL     string
	Current bool
}

func (p Pager) key() string {
	if p.Key == "" {
		return "page"
	}
	return p.Key
}

func (p Pager) link(n int) string {
	u, err := url.Parse(p.URL)
	if err != nil {
		return p.URL
	}
	q := u.Query()
	q.Del(p.key())
	if n > 1 {
		q.Set(p.key(), strconv.Itoa(n))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (p Pager) PrevURL() string {
	if p.Page <= 1 {
		return ""
	}
	return p.link(min(p.Page-1, p.Pages))
}

func (p Pager) NextURL() string {
	if p.Page >= p.Pages {
		return ""
	}
	return p.link(p.Page + 1)
}

// Links are the first and last page and those around the current one: seven at
// most, so the buttons stay in place while paging.
func (p Pager) Links() []PageLink {
	from, to := p.Page-1, p.Page+1
	if p.Page <= 4 {
		from, to = 2, 5
	} else if p.Page >= p.Pages-3 {
		from, to = p.Pages-4, p.Pages-1
	}
	if p.Pages <= 7 {
		from, to = 2, p.Pages-1
	}
	var out []PageLink
	add := func(n int) { out = append(out, PageLink{n, p.link(n), n == p.Page}) }
	add(1)
	if from > 2 {
		out = append(out, PageLink{})
	}
	for n := from; n <= to; n++ {
		add(n)
	}
	if to < p.Pages-1 {
		out = append(out, PageLink{})
	}
	if p.Pages > 1 {
		add(p.Pages)
	}
	if p.Open {
		out = append(out, PageLink{})
	}
	return out
}

// PageJump is the form that goes to a page by its number.
type PageJump struct {
	Action, Key string
	Hidden      url.Values
}

// Jump is nil while the numbers already link every page, or when the last page
// isn't known.
func (p Pager) Jump() *PageJump {
	u, err := url.Parse(p.URL)
	if err != nil || p.Open || p.Pages <= 7 {
		return nil
	}
	j := &PageJump{Key: p.key(), Hidden: u.Query()}
	j.Hidden.Del(j.Key)
	u.RawQuery = ""
	j.Action = u.String()
	return j
}
