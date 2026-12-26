// Package stats keeps the reading events tablets push, answers the tablet's
// statistics queries and renders the Library's Statistics view.
//
// The web Statistics page buckets days, weeks, months and years in the
// browser's zone (web.Location); the tablet's queries carry bare dates and
// use the server's local zone (time.Local).
package stats

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

// Event types (OnyxStatisticsModel.type) the statistics read.
const (
	typeOpen       = 0
	typePage       = 1 // carries the time spent on the previous page
	typeAnnotation = 2
	typeClose      = 5 // carries the time spent on the last page
	typeFinish     = 6
)

// timed holds the types whose durations add up to the reading time.
var timed = bun.In([]int{typePage, typeClose})

// clock is replaced in tests.
var clock = time.Now

type Event struct {
	bun.BaseModel `bun:"table:reading_events"`
	UserID        string `bun:"user_id,pk"`
	Mac           string `bun:"mac,pk"`
	UUID          string `bun:"uuid,pk"`
	DeviceID      string `bun:"device_id"`
	RowID         int64  `bun:"row_id"`
	DocID         string `bun:"doc_id"`
	MD5           string `bun:"md5"`
	Type          int    `bun:"type"`
	At            int64  `bun:"at"`
	DurationMS    int64  `bun:"duration_ms"`
	Title         string `bun:"title"`
	Name          string `bun:"name"`
	Author        string `bun:"author"` // JSON array
	Chapter       string `bun:"chapter"`
	Position      string `bun:"position"`
	OrgText       string `bun:"org_text"`
	Note          string `bun:"note"`
	Progress      string `bun:"progress"`
	Hidden        bool   `bun:"hidden"`
	UpdatedAt     int64  `bun:"updated_at"`
}

type Service struct {
	db      *bun.DB
	server  *web.Server
	devices *device.Service
	// Book finds a book in the library, for its title, author and cover; nil or
	// an error leaves the names the events carry, often a file name.
	Book func(ctx context.Context, userID, bookID string) (books.Book, error)
}

// Register wires the Statistics view, the book page's reading line and the
// tablet statistics API.
func Register(srv *web.Server, devices *device.Service) *Service {
	if devices == nil {
		devices = &device.Service{DB: srv.DB}
	}
	s := &Service{db: srv.DB, server: srv, devices: devices}
	devices.Statistics = s.push
	ok := func(w http.ResponseWriter, r *http.Request, _, _ string) {
		reply(w, 200, map[string]any{"result_code": 0, "data": ""})
	}
	srv.Register(web.RailItem{},
		web.Route{Pattern: "GET /library/statistics", Handler: srv.Require(http.HandlerFunc(s.page))},
		web.Route{Pattern: "POST /api/1/statistics/{$}", Handler: s.tablet(s.push)},
		web.Route{Pattern: "POST /api/1/statistics/update", Handler: s.tablet(s.update)},
		web.Route{Pattern: "POST /api/1/statistics/hideRecord", Handler: s.tablet(s.hide)},
		web.Route{Pattern: "POST /api/1/statistics/hideRecordByDocId", Handler: s.tablet(s.hide)},
		web.Route{Pattern: "POST /api/1/configUsers", Handler: s.tablet(ok)},
		web.Route{Pattern: "GET /api/1/statistics/readingInfo", Handler: s.tablet(s.readingInfo)},
		web.Route{Pattern: "GET /api/1/statistics/readTimeInfo", Handler: s.tablet(s.readTimeInfo)},
		web.Route{Pattern: "GET /api/1/statistics/readDistribute", Handler: s.tablet(s.readDistribute)},
		web.Route{Pattern: "GET /api/1/statistics/annotationList", Handler: s.tablet(s.annotations)},
		web.Route{Pattern: "GET /api/1/statistics/annotationByDocId", Handler: s.tablet(s.annotations)},
		web.Route{Pattern: "GET /api/1/statistics/annotationByMd5", Handler: s.tablet(s.annotations)},
		web.Route{Pattern: "GET /api/1/statistics/searchNote", Handler: s.tablet(s.annotations)},
		web.Route{Pattern: "GET /api/1/statistics/person/{mac}", Handler: s.tablet(func(w http.ResponseWriter, r *http.Request, _, _ string) {
			reply(w, 200, map[string]any{})
		})},
	)
	books.StatisticsURL = "/library/statistics"
	books.ReadingSummary = func(ctx context.Context, userID, bookID string, loc *time.Location) (string, error) {
		return BookSummary(ctx, s.db, userID, bookID, loc)
	}
	return s
}

func (s *Service) tablet(h func(w http.ResponseWriter, r *http.Request, userID, deviceID string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, dev, ok := s.devices.Authenticate(r)
		if !ok {
			failure(w, http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		h(w, r, user, dev)
	})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func failure(w http.ResponseWriter, status int) {
	reply(w, status, map[string]any{"code": -1, "result_code": -1, "error": http.StatusText(status)})
}

// jsonResponse is the JsonResponse envelope, whose data the client re-parses
// from a string.
func jsonResponse(w http.ResponseWriter, data any) {
	raw, _ := json.Marshal(data)
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": string(raw), "message": ""})
}

// model is the OnyxStatisticsModel fields Floox keeps.
type model struct {
	ID              int64           `json:"id"`
	UUID            string          `json:"uuid"`
	Action          string          `json:"action"`
	Type            int             `json:"type"`
	Mac             string          `json:"mac"`
	DocID           string          `json:"docId"`
	MD5             string          `json:"md5"`
	EventTime       instant         `json:"eventTime"`
	DurationTime    int64           `json:"durationTime"`
	HideRecord      bool            `json:"hideRecord"`
	Name            string          `json:"name"`
	Title           string          `json:"title"`
	Chapter         string          `json:"chapter"`
	Position        string          `json:"position"`
	OrgText         string          `json:"orgText"`
	Note            string          `json:"note"`
	Author          json.RawMessage `json:"author"`
	ReadingProgress json.RawMessage `json:"readingProgress"`
}

// instant is a Java Date as epoch milliseconds or a formatted string.
type instant int64

func (t *instant) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		return nil
	case float64:
		*t = instant(v)
		return nil
	case string:
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			*t = instant(n)
			return nil
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000-0700", "2006-01-02 15:04:05"} {
			if p, err := time.ParseInLocation(layout, v, time.Local); err == nil {
				*t = instant(p.UnixMilli())
				return nil
			}
		}
	}
	return fmt.Errorf("stats: unreadable eventTime %s", b)
}

// authorJSON takes a list, one name, or a list encoded as a string, which is
// how the tablet's own table keeps it.
func authorJSON(raw json.RawMessage) string {
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var one string
		if json.Unmarshal(raw, &one) == nil && one != "" && json.Unmarshal([]byte(one), &list) != nil {
			list = []string{one}
		}
	}
	if list == nil {
		list = []string{}
	}
	out, _ := json.Marshal(list)
	return string(out)
}

func (s *Service) push(w http.ResponseWriter, r *http.Request, user, dev string) {
	var list []model
	if err := json.NewDecoder(r.Body).Decode(&list); err != nil {
		failure(w, http.StatusBadRequest)
		return
	}
	if err := s.store(r.Context(), user, dev, r.Header.Get("Mac"), list); err != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": "", "message": ""})
}

func (s *Service) update(w http.ResponseWriter, r *http.Request, user, dev string) {
	var m model
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		failure(w, http.StatusBadRequest)
		return
	}
	if err := s.store(r.Context(), user, dev, r.Header.Get("Mac"), []model{m}); err != nil {
		failure(w, http.StatusInternalServerError)
		return
	}
	reply(w, 200, map[string]any{"result_code": 0, "data": ""})
}

// store applies a batch in order: the last row for a (mac, uuid) wins, and
// action "delete" removes it.
func (s *Service) store(ctx context.Context, user, dev, headerMac string, list []model) error {
	type key struct{ mac, uuid string }
	var order []key
	final := map[key]*Event{}
	now := time.Now().UnixMilli()
	for _, m := range list {
		k := key{strings.ToLower(strings.TrimSpace(m.Mac)), m.UUID}
		if k.mac == "" {
			k.mac = strings.ToLower(strings.TrimSpace(headerMac))
		}
		if k.mac == "" {
			k.mac = dev
		}
		if k.uuid == "" && m.ID > 0 {
			k.uuid = strconv.FormatInt(m.ID, 10)
		}
		if k.uuid == "" {
			continue // nothing to deduplicate or delete it by
		}
		if _, seen := final[k]; !seen {
			order = append(order, k)
		}
		if m.Action == "delete" {
			final[k] = nil
			continue
		}
		progress := strings.Trim(string(m.ReadingProgress), `"`)
		if progress == "null" {
			progress = ""
		}
		final[k] = &Event{UserID: user, Mac: k.mac, UUID: k.uuid, DeviceID: dev, RowID: m.ID, DocID: m.DocID, MD5: m.MD5,
			Type: m.Type, At: int64(m.EventTime), DurationMS: m.DurationTime, Title: m.Title, Name: m.Name,
			Author: authorJSON(m.Author), Chapter: m.Chapter, Position: m.Position, OrgText: m.OrgText, Note: m.Note,
			Progress: progress, Hidden: m.HideRecord, UpdatedAt: now}
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var rows []Event
		for _, k := range order {
			if e := final[k]; e != nil {
				rows = append(rows, *e)
				continue
			}
			if _, err := tx.NewDelete().Model((*Event)(nil)).Where("user_id = ? AND mac = ? AND uuid = ?", user, k.mac, k.uuid).Exec(ctx); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			return nil
		}
		q := tx.NewInsert().Model(&rows).On("CONFLICT (user_id, mac, uuid) DO UPDATE")
		for _, c := range []string{"device_id", "row_id", "doc_id", "md5", "type", "at", "duration_ms", "title", "name", "author",
			"chapter", "position", "org_text", "note", "progress", "hidden", "updated_at"} {
			q = q.Set(c + " = EXCLUDED." + c)
		}
		_, err := q.Exec(ctx)
		return err
	})
}

func (s *Service) hide(w http.ResponseWriter, r *http.Request, user, _ string) {
	var body struct {
		DocIDList []string `json:"docIdList"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		failure(w, http.StatusBadRequest)
		return
	}
	if len(body.DocIDList) > 0 {
		if _, err := s.db.NewUpdate().Model((*Event)(nil)).Set("hidden = TRUE").
			Where("user_id = ? AND doc_id IN (?)", user, bun.In(body.DocIDList)).Exec(r.Context()); err != nil {
			failure(w, http.StatusInternalServerError)
			return
		}
	}
	reply(w, 200, map[string]any{"result_code": 0, "data": ""})
}
