package stats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// dayStart, weekStart, monthStart and yearStart work in t's zone.
func dayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func weekStart(t time.Time, first time.Weekday) time.Time {
	d := dayStart(t)
	return d.AddDate(0, 0, -((int(d.Weekday()) - int(first) + 7) % 7))
}

func monthStart(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
}

func yearStart(t time.Time) time.Time {
	return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, t.Location())
}

// days lists the day starts from from (a day start) up to to.
func days(from, to time.Time) []time.Time {
	var out []time.Time
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out
}

func (s *Service) scalar(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err
}

// readTime sums the reading time in [from, to).
func (s *Service) readTime(ctx context.Context, user string, from, to int64) (int64, error) {
	return s.scalar(ctx, "SELECT COALESCE(SUM(duration_ms), 0) FROM reading_events WHERE user_id = ? AND type IN (?) AND at >= ? AND at < ?", user, timed, from, to)
}

// books counts the distinct books with an event of type typ in [from, to).
func (s *Service) books(ctx context.Context, user string, typ int, from, to int64) (int64, error) {
	return s.scalar(ctx, "SELECT COUNT(DISTINCT doc_id) FROM reading_events WHERE user_id = ? AND type = ? AND at >= ? AND at < ?", user, typ, from, to)
}

// tally spreads the reading time between bounds[0] and bounds[len-1] over
// the buckets the bounds delimit, and over tablets and books.
type tally struct {
	totals  []int64
	counts  []int
	devices map[string]int64
	docs    map[string]int64
}

func (s *Service) tally(ctx context.Context, user string, bounds []time.Time) (tally, error) {
	t := tally{totals: make([]int64, len(bounds)-1), counts: make([]int, len(bounds)-1), devices: map[string]int64{}, docs: map[string]int64{}}
	ms := make([]int64, len(bounds))
	for i, b := range bounds {
		ms[i] = b.UnixMilli()
	}
	rows, err := s.db.QueryContext(ctx, "SELECT type, at, duration_ms, device_id, doc_id FROM reading_events WHERE user_id = ? AND type IN (?) AND at >= ? AND at < ?",
		user, timed, ms[0], ms[len(ms)-1])
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, at, dur int64
		var dev, doc string
		if err = rows.Scan(&typ, &at, &dur, &dev, &doc); err != nil {
			return t, err
		}
		i := sort.Search(len(ms), func(i int) bool { return ms[i] > at }) - 1
		t.totals[i] += dur
		if typ == typePage {
			t.counts[i]++
		}
		t.devices[dev] += dur
		t.docs[doc] += dur
	}
	return t, rows.Err()
}

func (s *Service) readingInfo(w http.ResponseWriter, r *http.Request, user, _ string) {
	ctx := r.Context()
	today := dayStart(clock().In(time.Local))
	n, _ := strconv.Atoi(r.URL.Query().Get("recentFinishCount"))
	current, e1 := s.readTime(ctx, user, today.UnixMilli(), today.AddDate(0, 0, 1).UnixMilli())
	total, e2 := s.readTime(ctx, user, math.MinInt64, math.MaxInt64)
	read, e3 := s.books(ctx, user, typeOpen, math.MinInt64, math.MaxInt64)
	finished, e4 := s.books(ctx, user, typeFinish, math.MinInt64, math.MaxInt64)
	notes, e5 := s.scalar(ctx, "SELECT COUNT(DISTINCT org_text) FROM reading_events WHERE user_id = ? AND type = ?", user, typeAnnotation)
	recent, e6 := s.recentFinished(ctx, user, min(max(n, 0), 100))
	if errors.Join(e1, e2, e3, e4, e5, e6) != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	beans := make([]bean, 0, len(recent))
	for _, e := range recent {
		beans = append(beans, beanOf(e))
	}
	jsonResponse(w, map[string]any{"currentReadTime": current, "totalTime": total, "read": strconv.FormatInt(read, 10),
		"finished": strconv.FormatInt(finished, 10), "noteCount": strconv.FormatInt(notes, 10), "recentFinished": beans})
}

// recentFinished returns the latest visible finish event of the n most
// recently finished books.
func (s *Service) recentFinished(ctx context.Context, user string, n int) ([]Event, error) {
	if n == 0 {
		return nil, nil
	}
	var all []Event
	if err := s.db.NewSelect().Model(&all).Where("user_id = ? AND type = ? AND hidden = FALSE", user, typeFinish).
		OrderExpr("at DESC, uuid").Scan(ctx); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Event
	for _, e := range all {
		if !seen[e.DocID] && len(out) < n {
			seen[e.DocID] = true
			out = append(out, e)
		}
	}
	return out, nil
}

type readDay struct {
	Date      string `json:"date"`
	TotalTime int64  `json:"totalTime"`
	Count     int    `json:"count"`
}

type readTimeData struct {
	StartDate string    `json:"startDate"`
	EndDate   string    `json:"endDate"`
	TotalTime int64     `json:"totalTime"`
	AvgTime   int64     `json:"avgTime"`
	Days      []readDay `json:"days"`
}

// period is the tablet's ReadTimeDataBean for the days in [from, to); each
// day counts at most 24 hours, as the tablet's own computation does.
func (s *Service) period(ctx context.Context, user string, from, to time.Time) (readTimeData, error) {
	bounds := append(days(from, to), to)
	t, err := s.tally(ctx, user, bounds)
	if err != nil {
		return readTimeData{}, err
	}
	out := readTimeData{StartDate: from.Format(time.DateOnly), EndDate: to.AddDate(0, 0, -1).Format(time.DateOnly), Days: make([]readDay, len(t.totals))}
	for i, total := range t.totals {
		total = min(total, 24*time.Hour.Milliseconds())
		out.TotalTime += total
		out.Days[i] = readDay{Date: bounds[i].Format(time.DateOnly), TotalTime: total, Count: t.counts[i]}
	}
	out.AvgTime = out.TotalTime / int64(len(out.Days))
	return out, nil
}

func percent(f float64) string { return fmt.Sprintf("%.2f%%", f) }

func (s *Service) readTimeInfo(w http.ResponseWriter, r *http.Request, user, _ string) {
	q := r.URL.Query()
	date := dayStart(clock().In(time.Local))
	if v := q.Get("date"); v != "" {
		d, err := time.ParseInLocation(time.DateOnly, v, time.Local)
		if err != nil {
			failure(w, http.StatusBadRequest)
			return
		}
		date = d
	}
	// weekStart is java.util.Calendar's first day of the week: 1 Sunday … 7 Saturday.
	first, err := strconv.Atoi(q.Get("weekStart"))
	if err != nil || first < 1 || first > 7 {
		first = 1
	}
	start := weekStart(date, time.Weekday(first-1))
	prev, end := start.AddDate(0, 0, -7), start.AddDate(0, 0, 7)
	if q.Get("range") == "month" {
		start = monthStart(date)
		prev, end = start.AddDate(0, -1, 0), start.AddDate(0, 1, 0)
	}
	now, err := s.period(r.Context(), user, start, end)
	var pre readTimeData
	if err == nil {
		pre, err = s.period(r.Context(), user, prev, start)
	}
	if err != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	// rate compares the two totals; rateAdd is the change in whole minutes,
	// both as the tablet formats them when it computes them locally.
	rate, rateAdd := percent(100), percent(100)
	if pre.TotalTime > 0 {
		rate = percent(float64(now.TotalTime) / float64(pre.TotalTime) * 100)
		if preMin := pre.TotalTime / 60000; preMin > 0 {
			rateAdd = percent(float64(now.TotalTime/60000-preMin) / float64(preMin) * 100)
		}
	}
	if now.TotalTime > pre.TotalTime {
		rateAdd = "+" + rateAdd
	}
	jsonResponse(w, map[string]any{"now": now, "pre": pre, "rate": rate, "rateAdd": rateAdd, "enableShowRate": pre.TotalTime > 0, "weekStart": first})
}

// readDistribute is the average reading minutes per hour of the day over
// the days with any reading.
func (s *Service) readDistribute(w http.ResponseWriter, r *http.Request, user, _ string) {
	rows, err := s.db.QueryContext(r.Context(), "SELECT at, duration_ms FROM reading_events WHERE user_id = ? AND type IN (?)", user, timed)
	if err != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var hours [24]int64
	seen := map[int]bool{}
	for rows.Next() {
		var at, dur int64
		if err = rows.Scan(&at, &dur); err != nil {
			failure(w, http.StatusInternalServerError)
			return
		}
		t := time.UnixMilli(at).In(time.Local)
		seen[t.Year()*1000+t.YearDay()] = true
		hours[t.Hour()] += dur
	}
	if rows.Err() != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	out := make([]int, 24)
	for h, total := range hours {
		if len(seen) > 0 {
			out[h] = int(total / int64(len(seen)) / 60000)
		}
	}
	jsonResponse(w, out)
}

// bean is the tablet's StatisticsDataBean.
type bean struct {
	ID         int64           `json:"id"`
	AccountID  string          `json:"accountId"`
	Author     json.RawMessage `json:"author"`
	Chapter    string          `json:"chapter"`
	CreatedAt  string          `json:"createdAt"`
	UpdatedAt  string          `json:"updatedAt"`
	DocID      string          `json:"docId"`
	EventTime  int64           `json:"eventTime"`
	HideRecord bool            `json:"hideRecord"`
	Mac        string          `json:"mac"`
	MD5        string          `json:"md5"`
	Name       string          `json:"name"`
	Note       string          `json:"note"`
	OrgText    string          `json:"orgText"`
	Position   string          `json:"position"`
	Status     int             `json:"status"`
	Type       int             `json:"type"`
}

const beanTime = "2006-01-02T15:04:05.000-0700"

func beanOf(e Event) bean {
	return bean{ID: e.RowID, Author: json.RawMessage(e.Author), Chapter: e.Chapter,
		CreatedAt: time.UnixMilli(e.At).In(time.Local).Format(beanTime), UpdatedAt: time.UnixMilli(e.UpdatedAt).In(time.Local).Format(beanTime),
		DocID: e.DocID, EventTime: e.At, HideRecord: e.Hidden, Mac: e.Mac, MD5: e.MD5, Name: e.Name, Note: e.Note,
		OrgText: e.OrgText, Position: e.Position, Status: 1, Type: e.Type}
}

// annotations pages the visible annotations, newest first unless order=ASC,
// filtered by the endpoint's parameters. pageIndex is 1-based.
func (s *Service) annotations(w http.ResponseWriter, r *http.Request, user, _ string) {
	q := r.URL.Query()
	page, _ := strconv.ParseInt(q.Get("pageIndex"), 10, 64)
	page = min(max(page, 1), 100000)
	size, _ := strconv.ParseInt(q.Get("pageSize"), 10, 64)
	if size < 1 || size > 100 {
		size = 20
	}
	var list []Event
	sel := s.db.NewSelect().Model(&list).Where("user_id = ? AND type = ? AND hidden = FALSE", user, typeAnnotation)
	switch r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:] {
	case "annotationByDocId":
		sel = sel.Where("doc_id = ?", q.Get("docId"))
	case "annotationByMd5":
		sel = sel.Where("md5 = ?", q.Get("md5"))
	case "searchNote":
		if v := q.Get("noteText"); v != "" {
			sel = sel.Where("note LIKE ?", "%"+v+"%")
		}
		if v := q.Get("quoteText"); v != "" {
			sel = sel.Where("org_text LIKE ?", "%"+v+"%")
		}
	}
	dir := "DESC"
	if strings.EqualFold(q.Get("order"), "ASC") {
		dir = "ASC"
	}
	total, err := sel.OrderExpr("at " + dir + ", uuid").Limit(size).Offset((page - 1) * size).ScanAndCount(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	items := make([]bean, 0, len(list))
	for _, e := range list {
		items = append(items, beanOf(e))
	}
	jsonResponse(w, map[string]any{"currPage": page, "totalPage": (total + size - 1) / size, "totalCount": total, "items": items})
}

type bookMeta struct{ Title, Author string }

// titles names books from the latest events that carry a title or name.
func (s *Service) titles(ctx context.Context, user string, ids []string) (map[string]bookMeta, error) {
	out := map[string]bookMeta{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT doc_id, title, name, author FROM reading_events WHERE user_id = ? AND doc_id IN (?) AND (title <> '' OR name <> '') ORDER BY at", user, bun.In(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, name, author string
		if err = rows.Scan(&id, &title, &name, &author); err != nil {
			return nil, err
		}
		m := out[id]
		if title == "" {
			title = name
		}
		m.Title = title
		var names []string
		if json.Unmarshal([]byte(author), &names) == nil && len(names) > 0 {
			m.Author = strings.Join(names, ", ")
		}
		out[id] = m
	}
	return out, rows.Err()
}

// BookSummary is the book page's reading line, "" before any reading; the
// start date is shown in loc.
func BookSummary(ctx context.Context, db *bun.DB, userID, docID string, loc *time.Location) (string, error) {
	var started, read, n int64
	err := db.QueryRowContext(ctx, "SELECT COALESCE(MIN(at), 0), COALESCE(SUM(CASE WHEN type IN (?) THEN duration_ms ELSE 0 END), 0), COUNT(*) FROM reading_events WHERE user_id = ? AND doc_id = ?",
		timed, userID, docID).Scan(&started, &read, &n)
	if err != nil || n == 0 {
		return "", err
	}
	return "Started " + time.UnixMilli(started).In(loc).Format("2 Jan 2006") + " · " + duration(read) + " read", nil
}

// duration reads "57 min" or "1 h 03 min".
func duration(ms int64) string {
	m := ms / 60000
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %02d min", m/60, m%60)
}
