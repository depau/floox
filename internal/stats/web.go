package stats

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/depau/floox/internal/web"
)

type card struct{ Label, Value string }
type rangeLink struct {
	Label, URL string
	On         bool
}
type bar struct {
	Label, Value string
	// Shown is the part of Value that fits above the bar.
	Shown string
	Style template.CSS
	Today bool
}
type tabletTime struct {
	Name, Time string
	Percent    int
}
type bookTime struct{ URL, CoverURL, Title, Author, Time string }

func (b bookTime) Cover() web.Cover { return web.Cover{Title: b.Title, Author: b.Author} }

type view struct {
	// Empty: no tablet has sent any reading yet.
	Empty                      bool
	Cards                      []card
	Ranges                     []rangeLink
	Period, ChartLabel         string
	PrevURL, NextURL, TodayURL string
	Bars                       []bar
	Tablets                    []tabletTime
	Highlights, Notes          int64
	MostRead, Finished         []bookTime
}

func (s *Service) page(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	loc := web.Location(r)
	now := clock().In(loc)
	date := dayStart(now)
	if d, err := time.ParseInLocation(time.DateOnly, q.Get("date"), loc); err == nil {
		date = d
	}
	v, err := s.view(r.Context(), web.UserFrom(r.Context()).ID, q.Get("range"), date, now)
	if err != nil {
		http.Error(w, "Could not load statistics.", 500)
		return
	}
	p := s.server.Page(r, "Statistics", "library", v)
	p.Crumbs = []web.Crumb{{Label: "Library"}, {Label: "Statistics"}}
	web.Render(w, 200, "statistics", p)
}

func link(kind string, date time.Time) string {
	q := url.Values{}
	if kind != "week" {
		q.Set("range", kind)
	}
	if !date.IsZero() {
		q.Set("date", date.Format(time.DateOnly))
	}
	if len(q) == 0 {
		return "/library/statistics"
	}
	return "/library/statistics?" + q.Encode()
}

func bookURL(id string) string { return "/library/" + url.PathEscape(id) }

// view builds the page for the week (from Monday), month or year holding
// date; days start in now's zone.
func (s *Service) view(ctx context.Context, user, kind string, date, now time.Time) (view, error) {
	today := dayStart(now)
	week, month, year := weekStart(now, time.Monday), monthStart(now), yearStart(now)
	todayMs, e1 := s.readTime(ctx, user, today.UnixMilli(), today.AddDate(0, 0, 1).UnixMilli())
	weekMs, e2 := s.readTime(ctx, user, week.UnixMilli(), week.AddDate(0, 0, 7).UnixMilli())
	monthMs, e3 := s.readTime(ctx, user, month.UnixMilli(), month.AddDate(0, 1, 0).UnixMilli())
	finished, e4 := s.books(ctx, user, typeFinish, year.UnixMilli(), year.AddDate(1, 0, 0).UnixMilli())
	if err := errors.Join(e1, e2, e3, e4); err != nil {
		return view{}, err
	}
	v := view{Cards: []card{
		{"Today", duration(todayMs)},
		{"This Week", duration(weekMs)},
		{"This Month", duration(monthMs)},
		{"Daily Average (Weekly)", duration(weekMs / int64(len(days(week, today))+1))},
		{"Daily Average (Monthly)", duration(monthMs / int64(today.Day()))},
		{"Books finished this year", fmt.Sprint(finished)},
	}, ChartLabel: "Reading time per day"}
	sent, err := s.db.NewSelect().Model((*Event)(nil)).Where("user_id = ?", user).Exists(ctx)
	if err != nil {
		return view{}, err
	}
	v.Empty = !sent

	var start, end time.Time
	var bounds []time.Time
	label := func(t time.Time) string { return t.Format("2") }
	switch kind {
	case "month":
		start = monthStart(date)
		end = start.AddDate(0, 1, 0)
		bounds = days(start, end)
		v.Period = start.Format("January 2006")
	case "year":
		start = yearStart(date)
		end = start.AddDate(1, 0, 0)
		for m := start; m.Before(end); m = m.AddDate(0, 1, 0) {
			bounds = append(bounds, m)
		}
		label = func(t time.Time) string { return t.Format("Jan") }
		v.Period, v.ChartLabel = start.Format("2006"), "Reading time per month"
	default:
		kind = "week"
		start = weekStart(date, time.Monday)
		end = start.AddDate(0, 0, 7)
		bounds = days(start, end)
		label = func(t time.Time) string { return t.Format("Mon 2") }
		v.Period = period(start, end.AddDate(0, 0, -1))
	}
	step := func(t time.Time, n int) time.Time {
		switch kind {
		case "month":
			return t.AddDate(0, n, 0)
		case "year":
			return t.AddDate(n, 0, 0)
		}
		return t.AddDate(0, 0, 7*n)
	}
	for _, k := range []string{"week", "month", "year"} {
		v.Ranges = append(v.Ranges, rangeLink{Label: map[string]string{"week": "Week", "month": "Month", "year": "Year"}[k], URL: link(k, date), On: k == kind})
	}
	v.PrevURL, v.NextURL = link(kind, step(start, -1)), link(kind, step(start, 1))
	if now.Before(start) || !now.Before(end) {
		v.TodayURL = link(kind, time.Time{})
	}

	edges := append(bounds, end)
	t, err := s.tally(ctx, user, edges)
	if err != nil {
		return view{}, err
	}
	top := slices.Max(t.totals)
	for i, total := range t.totals {
		b := bar{Label: label(edges[i]), Value: "–", Style: "--bar: 0", Today: !today.Before(edges[i]) && today.Before(edges[i+1])}
		if total > 0 {
			b.Value, b.Style = duration(total), template.CSS(fmt.Sprintf("--bar: %.3f", float64(total)/float64(top)))
		}
		switch {
		case kind == "week" || total == 0 && kind == "year":
			b.Shown = b.Value
		case kind == "year" && total < 3600_000:
			b.Shown = fmt.Sprintf("%dm", total/60_000)
		case kind == "year":
			b.Shown = fmt.Sprintf("%dh", (total+1800_000)/3600_000)
		case total > 0 && i == slices.Index(t.totals, top):
			b.Shown = b.Value // a month has room for its longest day only
		}
		v.Bars = append(v.Bars, b)
	}

	var sum int64
	for _, d := range t.devices {
		sum += d
	}
	if sum > 0 {
		names := map[string]string{}
		rows, err := s.db.QueryContext(ctx, "SELECT id, name FROM devices WHERE user_id = ?", user)
		if err != nil {
			return view{}, err
		}
		for rows.Next() {
			var id, name string
			if err = rows.Scan(&id, &name); err != nil {
				rows.Close()
				return view{}, err
			}
			names[id] = name
		}
		rows.Close()
		for id, d := range t.devices {
			name := names[id]
			if name == "" {
				name = "Removed tablet"
			}
			v.Tablets = append(v.Tablets, tabletTime{Name: name, Time: duration(d), Percent: int(d * 100 / sum)})
		}
		slices.SortFunc(v.Tablets, func(a, b tabletTime) int { return cmp.Or(b.Percent-a.Percent, cmp.Compare(a.Name, b.Name)) })
	}

	if err = s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(CASE WHEN note <> '' THEN 1 ELSE 0 END), 0) FROM reading_events WHERE user_id = ? AND type = ? AND hidden = FALSE AND at >= ? AND at < ?",
		user, typeAnnotation, start.UnixMilli(), end.UnixMilli()).Scan(&v.Highlights, &v.Notes); err != nil {
		return view{}, err
	}

	var ids []string
	for id := range t.docs {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(t.docs[b], t.docs[a]), cmp.Compare(a, b)) })
	ids = ids[:min(len(ids), 3)]
	recent, err := s.recentFinished(ctx, user, 3)
	if err != nil {
		return view{}, err
	}
	all := slices.Clone(ids)
	for _, e := range recent {
		all = append(all, e.DocID)
	}
	meta, err := s.titles(ctx, user, all)
	if err != nil {
		return view{}, err
	}
	book := func(id, when string) bookTime {
		m := meta[id]
		var cover string
		if s.Book != nil {
			if b, err := s.Book(ctx, user, id); err == nil {
				cover = b.CoverURL
				if b.Title != "" {
					m = bookMeta{b.Title, b.Author}
				}
			}
		}
		if m.Title == "" {
			m.Title = "Untitled"
		}
		return bookTime{URL: bookURL(id), CoverURL: cover, Title: m.Title, Author: m.Author, Time: when}
	}
	for _, id := range ids {
		v.MostRead = append(v.MostRead, book(id, duration(t.docs[id])))
	}
	for _, e := range recent {
		v.Finished = append(v.Finished, book(e.DocID, time.UnixMilli(e.At).In(now.Location()).Format("2 Jan 2006")))
	}
	return v, nil
}

// period reads "14 – 20 Dec 2026", "30 Nov – 6 Dec 2026" or
// "28 Dec 2026 – 3 Jan 2027".
func period(first, last time.Time) string {
	switch {
	case first.Year() != last.Year():
		return first.Format("2 Jan 2006") + " – " + last.Format("2 Jan 2006")
	case first.Month() != last.Month():
		return first.Format("2 Jan") + " – " + last.Format("2 Jan 2006")
	}
	return first.Format("2") + " – " + last.Format("2 Jan 2006")
}
