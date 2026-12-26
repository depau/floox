package stats

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

type harness struct {
	t       *testing.T
	db      *bun.DB
	s       *Service
	journal *journal.Journal
	handler http.Handler
	cookies [2]*http.Cookie
}

func at(month time.Month, day, hour, minute int) int64 {
	year := 2026
	if month == 0 {
		year, month = 2025, time.December
	}
	return time.Date(year, month, day, hour, minute, 0, 0, time.Local).UnixMilli()
}

// now is Sunday 20 Dec 2026, 15:00 local.
var now = time.UnixMilli(at(time.December, 20, 15, 0))

func setup(t *testing.T) *harness {
	t.Helper()
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = time.Now })
	db := dbtest.Open(t)
	ctx := context.Background()
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	h := &harness{t: t, db: db, journal: journal.New(db)}
	for i, name := range []string{"alice", "bob"} {
		user, err := auth.AddUser(ctx, db, name+"@floox.test", name, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE users SET id = ?, boox_uid = ? WHERE id = ?`, name, "uid"+name, user.ID); err != nil {
			t.Fatal(err)
		}
		user.ID = name
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(ctx, rec, user); err != nil {
			t.Fatal(err)
		}
		h.cookies[i] = rec.Result().Cookies()[0]
	}
	for _, d := range []device.Device{
		{ID: "dev-a1", UserID: "alice", Name: "Note Air 2 Plus", Mac: "mac-a1"},
		{ID: "dev-a2", UserID: "alice", Name: "Poke 5", Mac: "mac-a2"},
		{ID: "dev-b", UserID: "bob", Name: "Bob's Tab", Mac: "mac-b"},
	} {
		d.Account, d.LoginHash, d.CompanionHash, d.BearerHash = "acct-"+d.ID, "x", "y-"+d.ID, "z-"+d.ID
		if _, err := db.NewInsert().Model(&d).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	devices := &device.Service{DB: db}
	books.Register(srv, h.journal, devices)
	h.s = Register(srv, devices)
	h.s.Book = func(_ context.Context, userID, id string) (books.Book, error) {
		return books.Book{CoverURL: "/cover/" + userID + "/" + id}, nil
	}
	h.handler = srv.Sessions(srv.Mux)
	return h
}

func (h *harness) push(mac string, events ...map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	raw, _ := json.Marshal(events)
	return h.do("POST", "/api/1/statistics/", string(raw), -1, mac)
}

// do sends a request as a web user (user >= 0) or a tablet (mac != "").
func (h *harness) do(method, target, body string, user int, mac string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if user >= 0 {
		r.AddCookie(h.cookies[user])
	}
	if mac != "" {
		r.Header.Set("Mac", mac)
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

// data unwraps a JsonResponse, whose data is a JSON string.
func (h *harness) data(w *httptest.ResponseRecorder, into any) {
	h.t.Helper()
	var env struct {
		ResultCode int     `json:"result_code"`
		Data       *string `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != 200 || env.ResultCode != 0 || env.Data == nil {
		h.t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal([]byte(*env.Data), into); err != nil {
		h.t.Fatalf("data %q: %v", *env.Data, err)
	}
}

func page(doc, title, author string, when int64, minutes int) map[string]any {
	return map[string]any{"type": 1, "docId": doc, "title": title, "author": []string{author}, "eventTime": when, "durationTime": minutes * 60000}
}

// seed pushes a synthetic reading history; uuids are assigned in order.
func (h *harness) seed() {
	h.t.Helper()
	batches := map[string][]map[string]any{
		"mac-a1": {
			{"type": 0, "docId": "b1", "eventTime": at(time.December, 14, 9, 59)},
			page("b1", "Middlemarch", "George Eliot", at(time.December, 14, 10, 0), 30),
			page("b1", "Middlemarch", "George Eliot", at(time.December, 20, 9, 0), 20),
			{"type": 0, "docId": "b2", "eventTime": at(time.November, 30, 23, 0)},
			page("b2", "The Odyssey", "Homer", at(time.December, 13, 23, 59), 10),
			page("b2", "The Odyssey", "Homer", at(time.December, 1, 8, 0), 15),
			page("b2", "The Odyssey", "Homer", at(time.November, 30, 23, 30), 5),
			{"type": 6, "docId": "b2", "eventTime": at(time.December, 1, 9, 0)},
			{"type": 6, "docId": "b3", "title": "Meditations", "eventTime": at(0, 31, 23, 0)},
			{"type": 2, "docId": "b1", "md5": "m1", "orgText": "q1", "eventTime": at(time.December, 15, 12, 0)},
			{"type": 2, "docId": "b1", "md5": "m1x", "orgText": "q2", "note": "my note", "eventTime": at(time.December, 16, 12, 0)},
			{"type": 2, "docId": "b2", "md5": "m2", "orgText": "q3", "eventTime": at(time.December, 2, 12, 0)},
		},
		"mac-a2": {page("b3", "Meditations", "Marcus Aurelius", at(time.December, 16, 21, 0), 40)},
		"mac-b": {
			page("bobbook", "Bob's Book", "Bob", at(time.December, 20, 10, 0), 50),
			{"type": 6, "docId": "bobbook", "eventTime": at(time.December, 20, 11, 0)},
		},
	}
	n := 0
	for mac, events := range batches {
		for _, e := range events {
			n++
			e["uuid"], e["id"], e["action"] = "u"+string(rune('a'+n)), n, "add"
		}
		if w := h.push(mac, events...); w.Code != 200 {
			h.t.Fatalf("seed %s: %d %s", mac, w.Code, w.Body)
		}
	}
}

// The companion sends the events with its own token. Pairing a tablet again
// gives it a new device entry; its MAC keeps the events from doubling.
func TestCompanionPush(t *testing.T) {
	h := setup(t)
	send := func(token, body string) int {
		r := httptest.NewRequest("POST", "/api/v1/boox/device/statistics", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.s.devices.ServeHTTP(w, r)
		return w.Code
	}
	page := func() string { return h.do("GET", "/library/statistics", "", 0, "").Body.String() }
	if !strings.Contains(page(), "No reading statistics yet") {
		t.Fatal("no notice without events")
	}
	if _, err := h.db.Exec("UPDATE devices SET companion_hash = ? WHERE id = 'dev-a1'", device.TokenHash("token")); err != nil {
		t.Fatal(err)
	}
	event := `[{"uuid":"u1","action":"add","type":1,"docId":"b1","eventTime":1766000000000,"durationTime":60000,"hideRecord":false}]`
	for _, step := range []struct {
		token, body string
		want        int
	}{{"wrong", event, 401}, {"token", "{", 400}, {"token", event, 200}} {
		if got := send(step.token, step.body); got != step.want {
			t.Fatalf("%s %s = %d, want %d", step.token, step.body, got, step.want)
		}
	}
	if _, err := h.db.Exec("UPDATE devices SET id = 'dev-again' WHERE id = 'dev-a1'"); err != nil {
		t.Fatal(err)
	}
	if got := send("token", event); got != 200 {
		t.Fatalf("again = %d", got)
	}
	var events []Event
	if err := h.db.NewSelect().Model(&events).Scan(context.Background()); err != nil || len(events) != 1 || events[0].UserID != "alice" || events[0].DurationMS != 60000 || events[0].DeviceID != "dev-again" {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if strings.Contains(page(), "No reading statistics yet") {
		t.Fatal("notice stays with events")
	}
	// As the tablet's table has them: the time on the last page is in the
	// closing event, and the authors are JSON in a string.
	at := now.Add(-time.Hour).UnixMilli()
	if got := send("token", fmt.Sprintf(`[{"uuid":"u2","type":0,"docId":"b2","eventTime":%d,"title":"Walden.epub","author":"[\"Henry Thoreau\"]"},
		{"uuid":"u3","type":1,"docId":"b2","eventTime":%d,"durationTime":180000},{"uuid":"u4","type":5,"docId":"b2","eventTime":%d,"durationTime":240000}]`, at, at, at)); got != 200 {
		t.Fatalf("closing = %d", got)
	}
	if p := page(); !strings.Contains(p, "Walden.epub</strong><p class=\"meta\">Henry Thoreau</p>") || strings.Count(p, "7 min") < 3 {
		t.Fatalf("page = %s", p)
	}
	h.s.Book = func(context.Context, string, string) (books.Book, error) {
		return books.Book{Title: "Walden", Author: "H. D. Thoreau"}, nil
	}
	if p := page(); !strings.Contains(p, "Walden</strong><p class=\"meta\">H. D. Thoreau</p>") {
		t.Fatalf("page = %s", p)
	}
}

func TestPush(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	steps := []struct {
		name, mac, body string
		code            int
		want            map[string]int64 // alice's uuid -> duration_ms
	}{
		{"unauthenticated", "", `[]`, 401, map[string]int64{}},
		{"malformed", "mac-a1", `{"uuid":"x"}`, 400, map[string]int64{}},
		{"adds, last row wins, delete in batch", "mac-a1", `[
			{"uuid":"u1","action":"add","type":1,"docId":"b1","eventTime":1766000000000,"durationTime":60000,"author":["A"],"readingProgress":0.5},
			{"uuid":"u1","action":"update","type":1,"docId":"b1","eventTime":1766000000000,"durationTime":120000,"author":"A"},
			{"uuid":"u2","action":"add","type":2,"docId":"b1","eventTime":"2026-12-20 10:00:00","orgText":"q","note":"n"},
			{"uuid":"u3","action":"add","type":1,"docId":"b1","eventTime":1766000000000,"durationTime":1},
			{"uuid":"u3","action":"delete"},
			{"type":1,"docId":"b1","durationTime":5}]`, 200, map[string]int64{"u1": 120000, "u2": 0}},
		{"row id stands in for uuid; model mac is the key", "mac-a1", `[{"id":7,"mac":"MAC-A1","type":1,"durationTime":3,"eventTime":"1766000000000"}]`, 200,
			map[string]int64{"u1": 120000, "u2": 0, "7": 3}},
		{"delete from another request", "mac-a1", `[{"uuid":"u2","action":"delete"}]`, 200, map[string]int64{"u1": 120000, "7": 3}},
		{"another user's same uuid stays apart", "mac-b", `[{"uuid":"u1","type":1,"durationTime":9,"eventTime":1}]`, 200, map[string]int64{"u1": 120000, "7": 3}},
		{"update endpoint", "mac-a1", `{"uuid":"u1","type":1,"docId":"b1","eventTime":1766000000000,"durationTime":180000,"author":["A"]}`, 200, map[string]int64{"u1": 180000, "7": 3}},
	}
	for _, step := range steps {
		path := "/api/1/statistics/"
		if step.name == "update endpoint" {
			path = "/api/1/statistics/update"
		}
		if w := h.do("POST", path, step.body, -1, step.mac); w.Code != step.code {
			t.Fatalf("%s: %d %s", step.name, w.Code, w.Body)
		}
		var rows []Event
		if err := h.db.NewSelect().Model(&rows).Where("user_id = 'alice'").Scan(ctx); err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, e := range rows {
			got[e.UUID] = e.DurationMS
			if e.Mac != "mac-a1" || e.DeviceID != "dev-a1" {
				t.Fatalf("%s: row %+v", step.name, e)
			}
		}
		if !reflect.DeepEqual(got, step.want) {
			t.Fatalf("%s: rows %v, want %v", step.name, got, step.want)
		}
	}
	var e Event
	if err := h.db.NewSelect().Model(&e).Where("user_id = 'alice' AND uuid = 'u1'").Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if e.Author != `["A"]` || e.Progress != "" || e.At != 1766000000000 {
		t.Fatalf("u1 = %+v", e)
	}
	var bob int
	if err := h.db.QueryRow(`SELECT count(*) FROM reading_events WHERE user_id = 'bob'`).Scan(&bob); err != nil || bob != 1 {
		t.Fatalf("bob rows = %d, %v", bob, err)
	}
}

func TestQueries(t *testing.T) {
	h := setup(t)
	h.seed()
	type info struct {
		CurrentReadTime, TotalTime int64
		Read, Finished, NoteCount  string
		RecentFinished             []map[string]any
	}
	type rtd struct {
		StartDate, EndDate string
		TotalTime, AvgTime int64
		Days               []struct {
			Date      string
			TotalTime int64
			Count     int
		}
	}
	type rti struct {
		Now, Pre       rtd
		Rate, RateAdd  string
		EnableShowRate bool
		WeekStart      int
	}
	type page struct {
		CurrPage, TotalPage, TotalCount int
		Items                           []map[string]any
	}
	min := func(n int64) int64 { return n * 60000 }
	docs := func(p page) (out []string) {
		for _, it := range p.Items {
			out = append(out, it["orgText"].(string))
		}
		return
	}
	cases := []struct {
		name, path, mac string
		check           func(t *testing.T, w *httptest.ResponseRecorder)
	}{
		{"readingInfo", "/api/1/statistics/readingInfo?recentFinishCount=5", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v info
			h.data(w, &v)
			if v.CurrentReadTime != min(20) || v.TotalTime != min(120) || v.Read != "2" || v.Finished != "2" || v.NoteCount != "3" {
				t.Fatalf("%+v", v)
			}
			if len(v.RecentFinished) != 2 || v.RecentFinished[0]["docId"] != "b2" || v.RecentFinished[1]["docId"] != "b3" ||
				v.RecentFinished[0]["eventTime"].(float64) != float64(at(time.December, 1, 9, 0)) {
				t.Fatalf("recentFinished %v", v.RecentFinished)
			}
		}},
		{"readingInfo, other tablet of the same user", "/api/1/statistics/readingInfo?recentFinishCount=1", "mac-a2", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v info
			h.data(w, &v)
			if v.TotalTime != min(120) || len(v.RecentFinished) != 1 {
				t.Fatalf("%+v", v)
			}
		}},
		{"readingInfo, other user", "/api/1/statistics/readingInfo", "mac-b", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v info
			h.data(w, &v)
			if v.TotalTime != min(50) || v.Read != "0" || v.Finished != "1" || v.NoteCount != "0" || len(v.RecentFinished) != 0 {
				t.Fatalf("%+v", v)
			}
		}},
		{"readTimeInfo week from Monday", "/api/1/statistics/readTimeInfo?date=2026-12-20&range=week&weekStart=2", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v rti
			h.data(w, &v)
			if v.Now.StartDate != "2026-12-14" || v.Now.EndDate != "2026-12-20" || v.Now.TotalTime != min(90) || v.Now.AvgTime != min(90)/7 || len(v.Now.Days) != 7 {
				t.Fatalf("now %+v", v.Now)
			}
			if d := v.Now.Days[2]; d.Date != "2026-12-16" || d.TotalTime != min(40) || d.Count != 1 {
				t.Fatalf("day %+v", d)
			}
			if v.Pre.StartDate != "2026-12-07" || v.Pre.TotalTime != min(10) || v.Rate != "900.00%" || v.RateAdd != "+800.00%" || !v.EnableShowRate || v.WeekStart != 2 {
				t.Fatalf("%+v", v)
			}
		}},
		{"readTimeInfo week from Sunday (default)", "/api/1/statistics/readTimeInfo?date=2026-12-20&range=week", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v rti
			h.data(w, &v)
			if v.Now.StartDate != "2026-12-20" || v.Now.TotalTime != min(20) || v.Pre.StartDate != "2026-12-13" || v.Pre.TotalTime != min(80) ||
				v.Rate != "25.00%" || v.RateAdd != "-75.00%" || v.WeekStart != 1 {
				t.Fatalf("%+v", v)
			}
		}},
		{"readTimeInfo month", "/api/1/statistics/readTimeInfo?date=2026-12-05&range=month", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v rti
			h.data(w, &v)
			if v.Now.StartDate != "2026-12-01" || v.Now.EndDate != "2026-12-31" || len(v.Now.Days) != 31 || v.Now.TotalTime != min(115) ||
				v.Pre.StartDate != "2026-11-01" || len(v.Pre.Days) != 30 || v.Pre.TotalTime != min(5) {
				t.Fatalf("%+v", v)
			}
		}},
		{"readTimeInfo without history", "/api/1/statistics/readTimeInfo?date=2026-12-20&range=week", "mac-b", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v rti
			h.data(w, &v)
			if v.Now.TotalTime != min(50) || v.Pre.TotalTime != 0 || v.EnableShowRate || v.Rate != "100.00%" || v.RateAdd != "+100.00%" {
				t.Fatalf("%+v", v)
			}
		}},
		{"readDistribute", "/api/1/statistics/readDistribute", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v []int
			h.data(w, &v)
			// 6 reading days: 30 min at 10, 20 at 9, 15 at 8, 15 at 23, 40 at 21.
			want := make([]int, 24)
			want[8], want[9], want[10], want[21], want[23] = 2, 3, 5, 6, 2
			if !reflect.DeepEqual(v, want) {
				t.Fatalf("%v", v)
			}
		}},
		{"annotationList", "/api/1/statistics/annotationList?pageIndex=1&pageSize=2&sort=eventTime&order=DESC", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if v.CurrPage != 1 || v.TotalPage != 2 || v.TotalCount != 3 || !reflect.DeepEqual(docs(v), []string{"q2", "q1"}) || v.Items[0]["note"] != "my note" {
				t.Fatalf("%+v", v)
			}
		}},
		{"annotationList second page ascending", "/api/1/statistics/annotationList?pageIndex=2&pageSize=2&order=ASC", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if v.CurrPage != 2 || !reflect.DeepEqual(docs(v), []string{"q2"}) {
				t.Fatalf("%+v", v)
			}
		}},
		{"annotationByDocId", "/api/1/statistics/annotationByDocId?docId=b1&pageIndex=1&pageSize=10", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if v.TotalCount != 2 || v.Items[0]["docId"] != "b1" || v.Items[0]["type"].(float64) != 2 {
				t.Fatalf("%+v", v)
			}
		}},
		{"annotationByMd5", "/api/1/statistics/annotationByMd5?md5=m1&pageIndex=1&pageSize=10", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if !reflect.DeepEqual(docs(v), []string{"q1"}) {
				t.Fatalf("%+v", v)
			}
		}},
		{"searchNote", "/api/1/statistics/searchNote?pageIndex=1&pageSize=10&noteText=my&quoteText=q", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if !reflect.DeepEqual(docs(v), []string{"q2"}) {
				t.Fatalf("%+v", v)
			}
		}},
		{"annotationList, other user", "/api/1/statistics/annotationList?pageIndex=1&pageSize=10", "mac-b", func(t *testing.T, w *httptest.ResponseRecorder) {
			var v page
			h.data(w, &v)
			if v.TotalCount != 0 || v.Items == nil {
				t.Fatalf("%+v", v)
			}
		}},
		{"person is a plain empty object", "/api/1/statistics/person/mac-a1", "mac-a1", func(t *testing.T, w *httptest.ResponseRecorder) {
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "{}" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		}},
		{"unauthenticated", "/api/1/statistics/readingInfo", "", func(t *testing.T, w *httptest.ResponseRecorder) {
			if w.Code != 401 {
				t.Fatalf("%d", w.Code)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.check(t, h.do("GET", c.path, "", -1, c.mac)) })
	}

	for _, post := range []struct{ path, body string }{
		{"/api/1/statistics/hideRecord", `{"docIdList":["b3"]}`},
		{"/api/1/statistics/hideRecordByDocId", `{"docIdList":["b2"]}`},
		{"/api/1/configUsers", `{"statistics":"1"}`},
	} {
		w := h.do("POST", post.path, post.body, -1, "mac-a1")
		var v map[string]any
		if json.Unmarshal(w.Body.Bytes(), &v); w.Code != 200 || v["result_code"].(float64) != 0 || v["data"] != "" {
			t.Fatalf("%s: %d %s", post.path, w.Code, w.Body)
		}
	}
	var v info
	h.data(h.do("GET", "/api/1/statistics/readingInfo?recentFinishCount=5", "", -1, "mac-a1"), &v)
	if len(v.RecentFinished) != 0 || v.TotalTime != min(120) {
		t.Fatalf("after hiding: %+v", v)
	}
	var p page
	h.data(h.do("GET", "/api/1/statistics/annotationList?pageIndex=1&pageSize=10", "", -1, "mac-a1"), &p)
	if !reflect.DeepEqual(docs(p), []string{"q2", "q1"}) {
		t.Fatalf("after hiding: %+v", p)
	}
}

func TestView(t *testing.T) {
	h := setup(t)
	h.seed()
	ctx := context.Background()
	day := func(d int) time.Time { return time.UnixMilli(at(time.December, d, 0, 0)) }
	build := func(user, kind string, date time.Time) view {
		t.Helper()
		v, err := h.s.view(ctx, user, kind, date, now)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	bars := func(v view) map[string]string {
		out := map[string]string{}
		for _, b := range v.Bars {
			out[b.Label] = b.Value
		}
		return out
	}

	w := build("alice", "", day(20))
	if want := []card{{"Today", "20 min"}, {"This Week", "1 h 30 min"}, {"This Month", "1 h 55 min"}, {"Daily Average (Weekly)", "12 min"},
		{"Daily Average (Monthly)", "5 min"}, {"Books finished this year", "1"}}; !reflect.DeepEqual(w.Cards, want) {
		t.Fatalf("cards %v", w.Cards)
	}
	if w.Period != "14 – 20 Dec 2026" || w.TodayURL != "" || w.PrevURL != "/library/statistics?date=2026-12-07" || len(w.Bars) != 7 || !w.Ranges[0].On {
		t.Fatalf("week %+v", w)
	}
	if b := bars(w); b["Mon 14"] != "30 min" || b["Wed 16"] != "40 min" || b["Thu 17"] != "–" || b["Sun 20"] != "20 min" {
		t.Fatalf("week bars %v", b)
	}
	if last := w.Bars[6]; !last.Today || last.Style != "--bar: 0.500" || w.Bars[2].Style != "--bar: 1.000" {
		t.Fatalf("bars %+v", w.Bars)
	}
	if want := []tabletTime{{"Note Air 2 Plus", "50 min", 55}, {"Poke 5", "40 min", 44}}; !reflect.DeepEqual(w.Tablets, want) {
		t.Fatalf("tablets %v", w.Tablets)
	}
	if w.Highlights != 2 || w.Notes != 1 {
		t.Fatalf("annotations %d %d", w.Highlights, w.Notes)
	}
	if want := []bookTime{{"/library/b1", "/cover/alice/b1", "Middlemarch", "George Eliot", "50 min"}, {"/library/b3", "/cover/alice/b3", "Meditations", "Marcus Aurelius", "40 min"}}; !reflect.DeepEqual(w.MostRead, want) {
		t.Fatalf("most read %v", w.MostRead)
	}
	if want := []bookTime{{"/library/b2", "/cover/alice/b2", "The Odyssey", "Homer", "1 Dec 2026"}, {"/library/b3", "/cover/alice/b3", "Meditations", "Marcus Aurelius", "31 Dec 2025"}}; !reflect.DeepEqual(w.Finished, want) {
		t.Fatalf("finished %v", w.Finished)
	}

	prev := build("alice", "week", day(13))
	if prev.Period != "7 – 13 Dec 2026" || prev.TodayURL != "/library/statistics" || bars(prev)["Sun 13"] != "10 min" || prev.NextURL != "/library/statistics?date=2026-12-14" {
		t.Fatalf("previous week %+v", prev)
	}
	if prev.Tablets[0].Time != "10 min" || prev.Highlights != 0 {
		t.Fatalf("previous week %+v", prev)
	}

	m := build("alice", "month", day(5))
	if m.Period != "December 2026" || len(m.Bars) != 31 || bars(m)["1"] != "15 min" || bars(m)["13"] != "10 min" || !m.Ranges[1].On ||
		m.PrevURL != "/library/statistics?date=2026-11-01&range=month" || m.Highlights != 3 {
		t.Fatalf("month %+v", m)
	}
	if !m.Bars[19].Today || m.Bars[18].Today {
		t.Fatal("today bar in month")
	}
	for i, b := range m.Bars {
		if want := map[bool]string{true: "40 min"}[i == 15]; b.Shown != want {
			t.Fatalf("month bar %d shows %q, want %q", i+1, b.Shown, want)
		}
	}

	y := build("alice", "year", day(5))
	if y.Period != "2026" || len(y.Bars) != 12 || bars(y)["Nov"] != "5 min" || bars(y)["Dec"] != "1 h 55 min" || y.ChartLabel != "Reading time per month" || y.TodayURL != "" {
		t.Fatalf("year %+v", y)
	}
	if y.Bars[9].Shown != "–" || y.Bars[10].Shown != "5m" || y.Bars[11].Shown != "2h" || w.Bars[2].Shown != "40 min" {
		t.Fatalf("shown %+v", y.Bars)
	}
	if last := build("alice", "year", time.UnixMilli(at(0, 1, 0, 0))); last.TodayURL != "/library/statistics?range=year" || len(last.Tablets) != 0 {
		t.Fatalf("last year %+v", last)
	}

	b := build("bob", "", day(20))
	if b.Cards[0].Value != "50 min" || b.Cards[5].Value != "1" || len(b.Tablets) != 1 || b.Tablets[0].Name != "Bob's Tab" || b.MostRead[0].Title != "Bob's Book" {
		t.Fatalf("bob %+v", b)
	}
}

func TestPages(t *testing.T) {
	h := setup(t)
	h.seed()
	body := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		raw, _ := io.ReadAll(w.Body)
		return string(raw)
	}
	alice := body(h.do("GET", "/library/statistics", "", 0, ""))
	for _, want := range []string{"Note Air 2 Plus", "Middlemarch", "1 h 30 min", `href="/library/statistics?date=2026-12-20&amp;range=month"`, "--bar: 1.000"} {
		if !strings.Contains(alice, want) {
			t.Fatalf("alice's page lacks %q", want)
		}
	}
	if strings.Contains(alice, "Bob") {
		t.Fatal("alice sees bob's reading")
	}
	if bob := body(h.do("GET", "/library/statistics?range=year", "", 1, "")); strings.Contains(bob, "Middlemarch") || !strings.Contains(bob, "Bob&#39;s Book") {
		t.Fatal("bob's page shows the wrong reading")
	}
	if w := h.do("GET", "/library/statistics", "", -1, ""); w.Code == 200 {
		t.Fatal("anonymous page served")
	}
	if !strings.Contains(body(h.do("GET", "/library", "", 0, "")), `href="/library/statistics">Statistics`) {
		t.Fatal("library lacks the statistics switch")
	}

	ctx := context.Background()
	for _, id := range []string{"b1", "b9"} {
		raw, _ := json.Marshal(map[string]any{"uniqueId": id, "user": "uidalice", "dbId": "uidalice-READER_LIBRARY", "modeType": 4, "status": 0, "title": "Book " + id, "name": id + ".epub", "type": "epub"})
		if err := h.journal.Ingest(ctx, "alice", journal.Doc{DocID: "uidalice#" + id, Rev: "1-t", Body: raw}); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(body(h.do("GET", "/library/b1", "", 0, "")), "Started 14 Dec 2026 · 50 min read") {
		t.Fatal("book page lacks the reading line")
	}
	if strings.Contains(body(h.do("GET", "/library/b9", "", 0, "")), "Started") {
		t.Fatal("reading line shown without reading")
	}
	if line, err := BookSummary(ctx, h.db, "bob", "b1", time.Local); err != nil || line != "" {
		t.Fatalf("bob's summary of alice's book = %q, %v", line, err)
	}
}
