package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// keepAlive re-sends the current state while the model is silent, inside the
// tablet's 60 s read timeout.
const keepAlive = 20 * time.Second

type options struct {
	Lang      string `json:"Lang"`
	WordCount int    `json:"WordCount"`
}

type historyMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type params struct {
	// Reading init (ReadingInitAssistantBean).
	BookName    string `json:"BookName"`
	BookContent string `json:"BookContent"`
	Author      string `json:"Author"`
	// Reading chat (AssistantRequestParams).
	SystemInfo    string `json:"SystemInfo"`
	ContextWindow string `json:"ContextWindow"`
	HighlightText string `json:"HighlightText"`
}

type contentPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// request is AssistantRequestInfo plus the AssistantReadingRequestInfo and
// reading init fields.
type request struct {
	ClusterType    string           `json:"ClusterType"`
	PromptType     string           `json:"PromptType"`
	CustomPrompt   string           `json:"CustomPrompt"`
	Engine         string           `json:"Engine"`
	Model          string           `json:"Model"`
	OutputFormat   string           `json:"OutputFormat"`
	ConversationID string           `json:"ConversationId"`
	RecordID       string           `json:"RecordId"`
	UserRecordID   string           `json:"UserRecordId"`
	TextList       []string         `json:"TextList"`
	Options        options          `json:"Options"`
	History        []historyMessage `json:"HistoryMessages"`
	Action         string           `json:"Action"`
	Params         params           `json:"Params"`
	UserMessage    json.RawMessage  `json:"UserMessage"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func text(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func (q *request) field(i int) string {
	if i < len(q.TextList) {
		return strings.TrimSpace(q.TextList[i])
	}
	return ""
}

// question is the user's own words, stored as the conversation record.
func (q *request) question() string {
	var parts []contentPart
	json.Unmarshal(q.UserMessage, &parts)
	var b []string
	for _, p := range parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			b = append(b, p.Text)
		}
	}
	if len(b) > 0 {
		return strings.Join(b, "\n")
	}
	return q.field(3)
}

func (q *request) system(base string) string {
	b := []string{base}
	if q.Options.Lang != "" {
		b = append(b, "Reply in "+q.Options.Lang+".")
	}
	if q.Options.WordCount > 0 {
		b = append(b, fmt.Sprintf("Keep the answer under %d words.", q.Options.WordCount))
	}
	switch q.OutputFormat {
	case "":
	case "markdown":
		b = append(b, "Format the answer with Markdown.")
	default:
		b = append(b, "Reply in plain text without Markdown.")
	}
	return strings.Join(b, " ")
}

func (q *request) history() []message {
	out := make([]message, 0, len(q.History))
	for _, h := range q.History {
		role := h.Role
		switch role {
		case "ai", "assistant":
			role = "assistant"
		case "system":
		default:
			role = "user"
		}
		if len(h.Content) > 0 {
			out = append(out, message{role, h.Content})
		}
	}
	return out
}

const assistantPrompt = "You are the AI assistant on a BOOX e-ink tablet."

// legacyMessages maps the TextList request (author, book, text, question).
func (q *request) legacyMessages() []message {
	instruction := strings.TrimSpace(q.CustomPrompt)
	if instruction == "" {
		for _, p := range prompts {
			if p.key == q.PromptType {
				instruction = p.text
			}
		}
	}
	var b []string
	if instruction != "" {
		b = append(b, instruction)
	}
	author, book := q.field(0), q.field(1)
	switch {
	case book != "" && author != "":
		b = append(b, fmt.Sprintf("Book: %q by %s", book, author))
	case book != "":
		b = append(b, fmt.Sprintf("Book: %q", book))
	}
	if t := q.field(2); t != "" {
		b = append(b, "Text:\n"+t)
	}
	if t := q.field(3); t != "" {
		b = append(b, t)
	}
	msgs := append([]message{{"system", text(q.system(assistantPrompt))}}, q.history()...)
	return append(msgs, message{"user", text(strings.Join(b, "\n\n"))})
}

// readingMessages maps the reading assistant request, whose system prompt is
// the one the init call returned.
func (q *request) readingMessages() []message {
	base := q.Params.SystemInfo
	if strings.TrimSpace(base) == "" {
		base = assistantPrompt
	}
	var parts []json.RawMessage
	if h := strings.TrimSpace(q.Params.HighlightText); h != "" {
		t := "Highlighted passage:\n" + h
		if c := strings.TrimSpace(q.Params.ContextWindow); c != "" {
			t += "\n\nSurrounding text:\n" + c
		}
		p, _ := json.Marshal(contentPart{Type: "text", Text: t})
		parts = append(parts, p)
	}
	var user []json.RawMessage
	json.Unmarshal(q.UserMessage, &user)
	parts = append(parts, user...)
	if len(user) == 0 {
		t := q.field(3)
		if t == "" {
			t = "Explain the highlighted passage."
		}
		p, _ := json.Marshal(contentPart{Type: "text", Text: t})
		parts = append(parts, p)
	}
	content, _ := json.Marshal(parts)
	msgs := append([]message{{"system", text(q.system(base))}}, q.history()...)
	return append(msgs, message{"user", content})
}

// reading serves both the reading init call (one JSON reply) and the reading
// stream, which share a URL and differ by body.
func (s *Service) reading(w http.ResponseWriter, r *http.Request) {
	var q request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&q) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	if q.Action == "init" && q.ClusterType == "" {
		if s.baseURL == "" {
			fail(w, codeNoPermission, notConfigured)
			return
		}
		p := q.Params
		intro := "You are a reading assistant on a BOOX e-ink tablet."
		switch {
		case p.BookName != "" && p.Author != "":
			intro = fmt.Sprintf("You are a reading assistant for the book %q by %s.", p.BookName, p.Author)
		case p.BookName != "":
			intro = fmt.Sprintf("You are a reading assistant for the book %q.", p.BookName)
		}
		if c := strings.TrimSpace(p.BookContent); c != "" {
			intro += " Use the excerpt below when it helps answer.\n\nExcerpt:\n" + c
		}
		ok(w, map[string]any{"systemPrompt": intro})
		return
	}
	s.stream(w, r, &q, true)
}

func (s *Service) legacy(w http.ResponseWriter, r *http.Request) {
	var q request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&q) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	s.stream(w, r, &q, false)
}

type line struct {
	Code    int      `json:"result_code"`
	Message string   `json:"message"`
	Final   bool     `json:"final"`
	Data    lineData `json:"data"`
}

type lineData struct {
	ResList      []string `json:"resList"`
	TotalWord    int      `json:"totalWord"`
	AIRecordID   string   `json:"aiRecordId,omitempty"`
	UserRecordID string   `json:"userRecordId,omitempty"`
}

// stream answers with newline-delimited AssistantResponseInfo lines. Reading
// lines carry new text only and the final line the whole text; legacy lines
// all carry the whole text so far.
func (s *Service) stream(w http.ResponseWriter, r *http.Request, q *request, incremental bool) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	rc := http.NewResponseController(w)
	emit := func(l line) error {
		if l.Data.ResList == nil {
			l.Data.ResList = []string{}
		}
		if err := enc.Encode(l); err != nil {
			return err
		}
		return rc.Flush()
	}
	if s.baseURL == "" {
		emit(line{Code: codeNoPermission, Message: notConfigured, Final: true})
		return
	}
	userID, _, authed := s.devices.Authenticate(r)
	if !authed {
		reply(w, 401, map[string]any{"code": -1, "result_code": -1, "error": http.StatusText(401)})
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	start := now()
	ids := lineData{AIRecordID: newID(), UserRecordID: q.UserRecordID}
	if ids.UserRecordID == "" {
		ids.UserRecordID = q.RecordID
	}
	if ids.UserRecordID == "" {
		ids.UserRecordID = newID()
	}
	action := q.Action
	if action == "" {
		action = "chat"
	}
	stored := func(id, account, content, userRecord string, status int, at int64) record {
		return record{UserID: userID, ID: id, ConversationID: q.ConversationID, Account: account, Action: action,
			Content: content, Engine: q.Engine, Model: q.Model, HighlightText: q.Params.HighlightText,
			HighlightAroundContext: q.Params.ContextWindow, Status: status, UserRecord: userRecord, CreatedAt: at, UpdatedAt: at}
	}
	if q.ConversationID != "" && q.UserRecordID == "" {
		if err := s.saveQuestion(ctx, stored(ids.UserRecordID, "user", q.question(), "", statusComplete, start)); err != nil {
			slog.Error("ai: saving question failed", "error", err)
			emit(line{Code: codeBusy, Message: "storage error", Final: true})
			return
		}
	}
	msgs := q.legacyMessages()
	if incremental {
		msgs = q.readingMessages()
	}

	deltas := make(chan string, 64)
	errc := make(chan error, 1)
	go func() {
		err := s.complete(ctx, msgs, deltas)
		close(deltas)
		errc <- err
	}()
	var full strings.Builder
	var pending string // whitespace-only deltas wait for the next word
	ticker := time.NewTicker(keepAlive)
	defer ticker.Stop()
	write := func(delta string) error {
		d := ids
		d.TotalWord = len(strings.Fields(full.String()))
		if incremental {
			d.ResList = []string{delta}
		} else {
			d.ResList = []string{full.String()}
		}
		return emit(line{Data: d})
	}
	var werr error
loop:
	for {
		select {
		case d, more := <-deltas:
			if !more {
				break loop
			}
			if werr != nil {
				continue // drain until complete returns after cancel
			}
			full.WriteString(d)
			if strings.TrimSpace(d) == "" {
				pending += d
				continue
			}
			werr = write(pending + d)
			pending = ""
			ticker.Reset(keepAlive)
		case <-ticker.C:
			if werr == nil {
				werr = write("")
			}
		}
		if werr != nil {
			cancel()
		}
	}
	err := <-errc
	result := full.String()
	if err != nil && ctx.Err() == nil {
		slog.Error("ai: completion failed", "error", err)
		emit(line{Code: codeBusy, Message: "The AI service failed", Final: true})
		return
	}
	status := statusComplete
	if ctx.Err() != nil {
		status = statusCancelled
	} else {
		d := ids
		d.ResList = []string{result}
		d.TotalWord = len(strings.Fields(result))
		emit(line{Final: true, Data: d})
	}
	if q.ConversationID != "" && result != "" {
		// The answer must sort after its question, even within the same millisecond.
		answer := stored(ids.AIRecordID, "ai", result, ids.UserRecordID, status, max(now(), start+1))
		answer.HighlightText, answer.HighlightAroundContext = "", ""
		if _, err := s.db.NewInsert().Model(&answer).Exec(context.WithoutCancel(r.Context())); err != nil {
			slog.Error("ai: saving answer failed", "error", err)
		}
	}
}

// complete streams an OpenAI-compatible chat completion, sending each content
// delta to out.
func (s *Service) complete(ctx context.Context, msgs []message, out chan<- string) error {
	body, err := json.Marshal(map[string]any{"model": s.model, "messages": msgs, "stream": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.baseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if s.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("upstream status %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		data, found := strings.CutPrefix(sc.Text(), "data:")
		if !found {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			return nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("upstream chunk: %w", err)
		}
		if chunk.Error != nil {
			return errors.New("upstream: " + chunk.Error.Message)
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content == "" {
				continue
			}
			select {
			case out <- c.Delta.Content:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return sc.Err()
}
