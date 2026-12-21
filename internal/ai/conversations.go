package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/uptrace/bun"
)

type conversation struct {
	bun.BaseModel `bun:"table:ai_conversations"`
	UserID        string `bun:",pk" json:"-"`
	ID            string `bun:",pk" json:"uniqueId"`
	Name          string `json:"name"`
	DocID         string `json:"docId"`
	CreatedAt     int64  `json:"createdAt"`
	UpdatedAt     int64  `json:"updatedAt"`
}

// Record status values (AssistantConstant CONVERSATION_REPLY_STATUS_*).
const (
	statusComplete  = 2
	statusCancelled = 4
)

type record struct {
	bun.BaseModel          `bun:"table:ai_records"`
	UserID                 string `bun:",pk" json:"-"`
	ID                     string `bun:",pk" json:"uniqueId"`
	ConversationID         string `json:"conversation"`
	Account                string `json:"account"`
	Action                 string `json:"action"`
	Content                string `json:"content"`
	Engine                 string `json:"engine"`
	Model                  string `json:"model"`
	HighlightText          string `json:"highlightText"`
	HighlightAroundContext string `json:"highlightAroundContext"`
	Status                 int    `json:"status"`
	UserRecord             string `json:"userRecord"`
	CreatedAt              int64  `json:"createdAt"`
	UpdatedAt              int64  `json:"updatedAt"`
}

// conversationInfo is the tablet's ConversationInfoBean.
type conversationInfo struct {
	UniqueID string `json:"uniqueId"`
	Name     string `json:"name"`
	DocID    string `json:"docId"`
	CreateAt int64  `json:"createAt"`
}

func (s *Service) createConversation(w http.ResponseWriter, r *http.Request, userID string) {
	var in conversationInfo
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	c := conversation{UserID: userID, ID: in.UniqueID, Name: in.Name, DocID: in.DocID, CreatedAt: in.CreateAt, UpdatedAt: now()}
	if c.ID == "" {
		c.ID = newID()
	}
	if c.CreatedAt <= 0 {
		c.CreatedAt = c.UpdatedAt
	}
	_, err := s.db.NewInsert().Model(&c).
		On("CONFLICT (user_id, id) DO UPDATE").Set("name = EXCLUDED.name, doc_id = EXCLUDED.doc_id, updated_at = EXCLUDED.updated_at").
		Exec(r.Context())
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, c)
}

func (s *Service) updateConversation(w http.ResponseWriter, r *http.Request, userID string) {
	var in conversationInfo
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	_, err := s.db.NewUpdate().Model((*conversation)(nil)).
		Set("name = ?", in.Name).Set("updated_at = ?", now()).
		Where("user_id = ? AND id = ?", userID, r.PathValue("id")).Exec(r.Context())
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, "")
}

// deleteConversations deletes one conversation, or all of them when the path
// names none; their records go with them.
func (s *Service) deleteConversations(w http.ResponseWriter, r *http.Request, userID string) {
	q := s.db.NewDelete().Model((*conversation)(nil)).Where("user_id = ?", userID)
	if id := r.PathValue("id"); id != "" {
		q = q.Where("id = ?", id)
	}
	if _, err := q.Exec(r.Context()); err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, "")
}

func (s *Service) deleteRecord(w http.ResponseWriter, r *http.Request, userID string) {
	_, err := s.db.NewDelete().Model((*record)(nil)).
		Where("user_id = ? AND conversation_id = ? AND id = ?", userID, r.PathValue("conversation"), r.PathValue("id")).Exec(r.Context())
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, "")
}

// after restricts a newest-first page to rows older than the cursor row.
func after(ctx context.Context, q *bun.SelectQuery, cursor *bun.SelectQuery) (*bun.SelectQuery, error) {
	var at struct {
		ID        string
		CreatedAt int64
	}
	err := cursor.Column("id", "created_at").Limit(1).Scan(ctx, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return q, nil
	}
	if err != nil {
		return nil, err
	}
	return q.Where("(created_at < ? OR (created_at = ? AND id < ?))", at.CreatedAt, at.CreatedAt, at.ID), nil
}

func like(s string) string { return "%" + strings.TrimSpace(s) + "%" }

func (s *Service) listConversations(w http.ResponseWriter, r *http.Request, userID string) {
	ctx := r.Context()
	query := r.URL.Query()
	list := []conversation{}
	q := s.db.NewSelect().Model(&list).Where("user_id = ?", userID).OrderExpr("created_at DESC, id DESC").Limit(pageSize(r))
	if v := query.Get("query"); strings.TrimSpace(v) != "" {
		q = q.Where("name LIKE ?", like(v))
	}
	var err error
	if id := query.Get("recordId"); id != "" {
		q, err = after(ctx, q, s.db.NewSelect().Model((*conversation)(nil)).Where("user_id = ? AND id = ?", userID, id))
	}
	if err == nil {
		err = q.Scan(ctx)
	}
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, resultData(list))
}

func (s *Service) listRecords(w http.ResponseWriter, r *http.Request, userID string) {
	ctx := r.Context()
	query := r.URL.Query()
	conversationID := r.PathValue("id")
	list := []record{}
	q := s.db.NewSelect().Model(&list).Where("user_id = ? AND conversation_id = ?", userID, conversationID).
		OrderExpr("created_at DESC, id DESC").Limit(pageSize(r))
	if v := query.Get("query"); strings.TrimSpace(v) != "" {
		q = q.Where("content LIKE ?", like(v))
	}
	var err error
	if id := query.Get("recordId"); id != "" {
		q, err = after(ctx, q, s.db.NewSelect().Model((*record)(nil)).Where("user_id = ? AND conversation_id = ? AND id = ?", userID, conversationID, id))
	}
	if err == nil {
		err = q.Scan(ctx)
	}
	if err != nil {
		fail(w, codeBusy, "storage error")
		return
	}
	ok(w, resultData(list))
}

// saveQuestion stores the user's record, creating its conversation when the
// tablet started it offline. A regenerated answer reuses the stored question.
func (s *Service) saveQuestion(ctx context.Context, q record) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		name := []rune(strings.TrimSpace(q.Content))
		if len(name) > 40 {
			name = name[:40]
		}
		c := conversation{UserID: q.UserID, ID: q.ConversationID, Name: string(name), CreatedAt: q.CreatedAt, UpdatedAt: q.CreatedAt}
		if _, err := tx.NewInsert().Model(&c).On("CONFLICT (user_id, id) DO UPDATE").Set("updated_at = EXCLUDED.updated_at").Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewInsert().Model(&q).On("CONFLICT (user_id, id) DO NOTHING").Exec(ctx)
		return err
	})
}
