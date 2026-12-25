package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/kosync"
)

// progressPusher sends each external book's latest reading position after 30 s without changes.
type progressPusher struct {
	s      *Service
	delay  time.Duration
	mu     sync.Mutex
	timers map[string]*time.Timer
	sent   map[string]string
}

func (s *Service) watchProgress(j *journal.Journal, delay time.Duration) {
	p := &progressPusher{s: s, delay: delay, timers: map[string]*time.Timer{}, sent: map[string]string{}}
	j.OnChange(p.changed)
	go func() {
		<-s.ctx.Done()
		p.mu.Lock()
		for _, t := range p.timers {
			t.Stop()
		}
		p.mu.Unlock()
	}()
}
func (p *progressPusher) changed(_ context.Context, d journal.Doc) {
	if d.Deleted || !strings.HasSuffix(d.DbID, "-READER_LIBRARY") || len(d.Body) == 0 {
		return
	}
	key := d.UserID + "\x00" + d.DocID
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.s.ctx.Err() != nil {
		return
	}
	if t := p.timers[key]; t != nil {
		t.Reset(p.delay)
		return
	}
	p.timers[key] = time.AfterFunc(p.delay, func() { p.mu.Lock(); delete(p.timers, key); p.mu.Unlock(); p.push(d.UserID, d.DocID) })
}
func position(body map[string]any) (string, float64, bool) {
	text := func(k string) string {
		switch v := body[k].(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		}
		return ""
	}
	if text("readingStatus") == "2" {
		return "100", 1, true
	}
	raw := text("progress")
	var pct float64
	if done, total, ok := strings.Cut(raw, "/"); ok {
		a, e1 := strconv.ParseFloat(done, 64)
		b, e2 := strconv.ParseFloat(total, 64)
		if e1 != nil || e2 != nil || b <= 0 || a < 0 || a > b {
			return "", 0, false
		}
		pct = a / b
	} else {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v < 0 || v > 1 {
			return "", 0, false
		}
		pct = v
	}
	return strconv.FormatFloat(pct*100, 'f', -1, 64), pct, true
}
func (p *progressPusher) push(userID, docKey string) {
	s := p.s
	ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
	defer cancel()
	nativeID := docKey
	if _, id, ok := strings.Cut(docKey, "#"); ok {
		nativeID = id
	}
	var raw string
	if err := s.DB.QueryRowContext(ctx, "SELECT body FROM docs WHERE user_id = ? AND doc_id = ? AND deleted = ?", userID, docKey, false).Scan(&raw); err != nil {
		return
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var body map[string]any
	if d.Decode(&body) != nil {
		return
	}
	progress, pct, ok := position(body)
	if !ok {
		return
	}
	var rows []struct {
		ExternalBook
		KosyncURL, KosyncUsername, KosyncPasswordEnc string
	}
	if err := s.DB.NewRaw("SELECT b.*, s.kosync_url, s.kosync_username, s.kosync_password_enc FROM external_books b JOIN sources s ON s.id = b.source_id AND s.user_id = b.user_id WHERE b.user_id = ? AND b.doc_id = ? AND s.kosync_enabled = ?", userID, nativeID, true).Scan(ctx, &rows); err != nil {
		s.logError("kosync lookup failed", err)
		return
	}
	var deviceID string
	_ = s.DB.QueryRowContext(ctx, "SELECT id FROM devices WHERE user_id = ? ORDER BY last_seen_at DESC LIMIT 1", userID).Scan(&deviceID)
	for _, row := range rows {
		progress := progress
		if page, pages, ok := strings.Cut(fmt.Sprint(body["progress"]), "/"); ok && slices.Contains([]string{"PDF", "CBZ", "CBR"}, row.Format) {
			// In formats with fixed pages the position is the page number.
			if progress = page; pct == 1 {
				progress = pages
			}
		}
		mark := userID + "\x00" + row.KoreaderMD5 + "\x00" + row.KosyncURL
		p.mu.Lock()
		same := p.sent[mark] == progress
		p.mu.Unlock()
		if same {
			continue
		}
		password, err := s.password(row.KosyncPasswordEnc)
		if err != nil {
			s.logError("kosync password unavailable", err)
			continue
		}
		c := kosync.New(row.KosyncURL, row.KosyncUsername, password)
		c.HTTP = s.HTTP
		position := kosync.Progress{Document: row.KoreaderMD5, Progress: progress, Percentage: pct, Device: "Floox", DeviceID: deviceID}
		if _, err = c.Push(ctx, position); errors.Is(err, kosync.ErrUnknownDocument) {
			if hash, herr := s.rehash(ctx, row.ExternalBook); herr != nil {
				err = errors.Join(err, herr)
			} else if hash != row.KoreaderMD5 {
				position.Document = hash
				_, err = c.Push(ctx, position)
			}
		}
		if err != nil {
			s.logError("kosync push failed", err)
			continue
		}
		p.mu.Lock()
		p.sent[mark] = progress
		p.mu.Unlock()
	}
}

// rehash reads a book's file again: Grimmory knows a file only by its current
// contents, which change when it writes edited metadata into it.
func (s *Service) rehash(ctx context.Context, b ExternalBook) (string, error) {
	d, err := s.download(ctx, b)
	if err != nil {
		return "", err
	}
	defer d.Body.Close()
	file, err := os.CreateTemp("", "floox-book-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	size, err := io.Copy(file, d.Body)
	if err != nil {
		return "", err
	}
	hash, err := kosync.PartialMD5(file, size)
	if err == nil && hash != b.KoreaderMD5 {
		_, err = s.DB.NewUpdate().Model(&b).Set("koreader_md5 = ?", hash).WherePK().Exec(ctx)
	}
	return hash, err
}
