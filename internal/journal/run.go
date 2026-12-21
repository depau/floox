// Derived from Aragonite Alexandria Server internal/boox/journal.go, Apache-2.0.
package journal

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"

	"github.com/depau/floox/internal/gateway"
)

// changesPage is one admin _changes response.
type changesPage struct {
	Results []struct {
		ID      string `json:"id"`
		Deleted bool   `json:"deleted"`
		Changes []struct {
			Rev string `json:"rev"`
		} `json:"changes"`
	} `json:"results"`
	LastSeq string `json:"last_seq"`
}

// sinceName keys the per-user cursor in journal_state.
func sinceName(uid string) string { return "since:" + uid }

// since reads a user's persisted changes-feed cursor; "" before the first
// run for that user.
func (j *Journal) since(ctx context.Context, uid string) (string, error) {
	var value string
	err := j.db.QueryRowContext(ctx, `SELECT value FROM journal_state WHERE name = ?`, sinceName(uid)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (j *Journal) saveSince(ctx context.Context, uid, seq string) error {
	_, err := j.db.ExecContext(ctx, `INSERT INTO journal_state (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, sinceName(uid), seq)
	return err
}

// userUIDs lists every enrolled user's boox_uid.
func (j *Journal) userUIDs(ctx context.Context) ([]string, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT boox_uid FROM users WHERE boox_uid IS NOT NULL AND boox_uid <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uids []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		uids = append(uids, uid)
	}
	return uids, rows.Err()
}

// feedPage fetches one page of the user's channel from the admin changes
// feed.
func (j *Journal) feedPage(ctx context.Context, uid, since string) (changesPage, error) {
	var page changesPage
	query := url.Values{
		"style":    {"all_docs"},
		"filter":    {"sync_gateway/bychannel"},
		"channels": {uid},
		"limit":    {"64"},
	}
	if since != "" {
		query.Set("since", since)
	}
	err := j.gw.Request(ctx, "GET", "/_changes?"+query.Encode(), nil, &page)
	return page, err
}

// fetchDoc reads the current winner of one document from the admin API.
// A missing document is a deletion: the caller gets ok=false, not an error.
func (j *Journal) fetchDoc(ctx context.Context, docID string) (map[string]any, bool, error) {
	var body map[string]any
	err := j.gw.Request(ctx, "GET", "/"+url.PathEscape(docID), nil, &body)
	if err != nil {
		var status gateway.UpstreamError
		if errors.As(err, &status) && status.Status == 404 {
			return nil, false, nil
		}
		return nil, false, err
	}
	return body, true, nil
}

// Run polls each enrolled user's channel on the admin changes feed and
// ingests every changed document, advancing that user's persisted since
// cursor only after the page is fully written. One user's failure stops the
// run before its cursor moves, so nothing is lost. Run returns the number
// ingested across all users.
func (j *Journal) Run(ctx context.Context) (int, error) {
	uids, err := j.userUIDs(ctx)
	if err != nil {
		return 0, err
	}
	ingested := 0
	for _, uid := range uids {
		userID, err := j.userForUID(ctx, uid)
		if err != nil {
			if errors.Is(err, ErrUserNotFound) {
				continue
			}
			return ingested, err
		}
		n, err := j.runUser(ctx, userID, uid)
		ingested += n
		if err != nil {
			return ingested, err
		}
	}
	return ingested, nil
}

// runUser drains one user's channel feed to its current end.
func (j *Journal) runUser(ctx context.Context, userID, uid string) (int, error) {
	since, err := j.since(ctx, uid)
	if err != nil {
		return 0, err
	}
	ingested := 0
	for {
		page, err := j.feedPage(ctx, uid, since)
		if err != nil {
			return ingested, err
		}
		if page.LastSeq == "" {
			return ingested, errors.New("journal: missing gateway cursor")
		}
		for _, change := range page.Results {
			if strings.HasPrefix(change.ID, "_user/") || strings.HasPrefix(change.ID, "_role/") {
				continue
			}
			if err := j.applyChange(ctx, userID, change.ID, change.Deleted); err != nil {
				return ingested, err
			}
			ingested++
		}
		since = page.LastSeq
		if len(page.Results) < 64 {
			break
		}
	}
	if err := j.saveSince(ctx, uid, since); err != nil {
		return ingested, err
	}
	return ingested, nil
}

// applyChange fetches a document's current winner and ingests it, or records
// a deletion tombstone when the gateway no longer has it.
func (j *Journal) applyChange(ctx context.Context, userID, docID string, deleted bool) error {
	body, exists, err := j.fetchDoc(ctx, docID)
	if err != nil {
		return err
	}
	if !exists || deleted {
		// The gateway dropped the body: keep the last known rev so the
		// projection shows which revision deleted the document.
		rev := ""
		_ = j.db.QueryRowContext(ctx, `SELECT rev FROM docs WHERE user_id = ? AND doc_id = ?`, userID, docID).Scan(&rev)
		return j.Ingest(ctx, userID, Doc{DocID: docID, Rev: rev, Deleted: true})
	}
	raw, err := marshalNumbers(body)
	if err != nil {
		return err
	}
	return j.Ingest(ctx, userID, Doc{DocID: docID, Body: raw})
}
