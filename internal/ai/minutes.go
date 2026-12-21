package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// Meeting minutes status values (MeetingMinutesStatus).
const (
	minutesSuccess    = 1
	minutesFailed     = 2
	minutesGenerating = 3
)

// minutesTimeout bounds one summary; a ticket still generating after it was
// lost to a restart and reads as failed.
const minutesTimeout = 10 * time.Minute

type minutesJob struct {
	bun.BaseModel `bun:"table:ai_minutes"`
	Ticket        string `bun:",pk"`
	UserID        string
	Status        int
	Result        string
	CreatedAt     int64
}

type minutesOption struct{ key, desc, text string }

var minutesOptions = []minutesOption{
	{"summary", "Summary", "a short summary"},
	{"actionItems", "Action items", "the action items, with owners when named"},
	{"decisions", "Decisions", "the decisions taken"},
}

func (s *Service) minutesOptions(w http.ResponseWriter, r *http.Request) {
	list := make([]map[string]any, len(minutesOptions))
	for i, o := range minutesOptions {
		list[i] = map[string]any{"key": o.key, "desc": o.desc, "enable": true, "selected": o.key != "decisions"}
	}
	ok(w, list)
}

func (s *Service) minutes(w http.ResponseWriter, r *http.Request, userID string) {
	var in struct {
		Content string   `json:"content"`
		Prompts []string `json:"prompts"`
		Lang    string   `json:"lang"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	var wanted []string
	for _, o := range minutesOptions {
		for _, p := range in.Prompts {
			if p == o.key {
				wanted = append(wanted, o.text)
			}
		}
	}
	if len(wanted) == 0 {
		wanted = []string{minutesOptions[0].text}
	}
	system := "You write meeting minutes from a transcript. Include " + strings.Join(wanted, ", ") + ". Reply in plain text without Markdown."
	if in.Lang != "" {
		system += " Write in " + in.Lang + "."
	}
	job := minutesJob{Ticket: newID(), UserID: userID, Status: minutesGenerating, CreatedAt: now()}
	if _, err := s.db.NewInsert().Model(&job).Exec(r.Context()); err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	msgs := []message{{"system", text(system)}, {"user", text(in.Content)}}
	go s.summarize(job.Ticket, msgs)
	ok(w, map[string]any{"status": job.Status, "ticket": job.Ticket, "result": ""})
}

func (s *Service) summarize(ticket string, msgs []message) {
	ctx, cancel := context.WithTimeout(context.Background(), minutesTimeout)
	defer cancel()
	out := make(chan string, 64)
	errc := make(chan error, 1)
	go func() { errc <- s.complete(ctx, msgs, out); close(out) }()
	var b strings.Builder
	for d := range out {
		b.WriteString(d)
	}
	status, result := minutesSuccess, strings.TrimSpace(b.String())
	if err := <-errc; err != nil || result == "" {
		slog.Error("ai: meeting minutes failed", "error", err)
		status, result = minutesFailed, ""
	}
	_, err := s.db.NewUpdate().Model((*minutesJob)(nil)).Set("status = ?", status).Set("result = ?", result).
		Where("ticket = ?", ticket).Exec(context.Background())
	if err != nil {
		slog.Error("ai: saving meeting minutes failed", "error", err)
	}
}

func (s *Service) queryMinutes(w http.ResponseWriter, r *http.Request, userID string) {
	job := minutesJob{}
	err := s.db.NewSelect().Model(&job).Where("ticket = ? AND user_id = ?", r.URL.Query().Get("ticket"), userID).Scan(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, codeBusy, "unknown ticket")
		return
	}
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	if job.Status == minutesGenerating && now()-job.CreatedAt > (minutesTimeout+time.Minute).Milliseconds() {
		job.Status = minutesFailed
	}
	ok(w, map[string]any{"status": job.Status, "ticket": job.Ticket, "result": job.Result})
}
