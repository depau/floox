package replicator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Gateway addresses the Sync Gateway database Import reads through its
// admin API.
type Gateway struct{ AdminURL, Username, Password, Database string }

// Import copies each Floox user's documents from a Sync Gateway database
// (the user's channel "<boox_uid>") into revs, with revision history and
// attachments, and projects them into the journal. Revisions already
// stored are skipped, so a rerun resumes. It returns the number written.
func (r *Replicator) Import(ctx context.Context, gw Gateway) (int, error) {
	if u, err := url.Parse(gw.AdminURL); err != nil || u.Host == "" || gw.Database == "" || strings.ContainsAny(gw.Database, "/?#%") {
		return 0, errors.New("import: a Sync Gateway admin URL and database name are required")
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id, boox_uid FROM users WHERE boox_uid IS NOT NULL AND boox_uid <> ''`)
	if err != nil {
		return 0, err
	}
	type user struct{ id, uid string }
	var users []user
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.id, &u.uid); err != nil {
			rows.Close()
			return 0, err
		}
		users = append(users, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	written := 0
	for _, u := range users {
		n, err := r.importUser(ctx, gw, u.id, u.uid)
		written += n
		if err != nil {
			return written, fmt.Errorf("import user %s: %w", u.id, err)
		}
	}
	return written, nil
}

const importPage = 200

var errNotFound = errors.New("sync gateway: not found")

// sgGet reads one Sync Gateway admin API JSON response. It asks for JSON
// explicitly, so attachments=true returns inline base64 attachments instead
// of a multipart body.
func sgGet(ctx context.Context, gw Gateway, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(gw.AdminURL, "/")+"/"+gw.Database+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(gw.Username, gw.Password)
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return errNotFound
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("sync gateway: HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (r *Replicator) importUser(ctx context.Context, gw Gateway, userID, uid string) (int, error) {
	written := 0
	since := ""
	for {
		query := url.Values{"style": {"all_docs"}, "filter": {"sync_gateway/bychannel"}, "channels": {uid}, "limit": {fmt.Sprint(importPage)}}
		if since != "" {
			query.Set("since", since)
		}
		var page struct {
			Results []struct {
				ID      string `json:"id"`
				Deleted bool   `json:"deleted"`
				Changes []struct {
					Rev string `json:"rev"`
				} `json:"changes"`
			} `json:"results"`
			LastSeq json.RawMessage `json:"last_seq"`
		}
		if err := sgGet(ctx, gw, "/_changes?"+query.Encode(), &page); err != nil {
			return written, err
		}
		for _, change := range page.Results {
			if strings.HasPrefix(change.ID, "_user/") || strings.HasPrefix(change.ID, "_role/") || len(change.Changes) == 0 {
				continue
			}
			stored, err := r.importDoc(ctx, gw, userID, change.ID, change.Changes[0].Rev, change.Deleted)
			if err != nil {
				return written, fmt.Errorf("doc %s: %w", change.ID, err)
			}
			if stored {
				written++
			}
		}
		since = strings.Trim(string(page.LastSeq), `"`)
		if len(page.Results) < importPage {
			return written, nil
		}
	}
}

// importDoc fetches one document's winning revision with its history and
// inline attachment bytes; a deleted document whose tombstone is gone is
// imported as a bare tombstone.
func (r *Replicator) importDoc(ctx context.Context, gw Gateway, userID, docID, rev string, deleted bool) (bool, error) {
	path := "/" + url.PathEscape(docID) + "?revs=true&attachments=true"
	if deleted {
		path += "&rev=" + url.QueryEscape(rev)
	}
	doc := map[string]json.RawMessage{}
	err := sgGet(ctx, gw, path, &doc)
	if deleted && errors.Is(err, errNotFound) {
		doc = map[string]json.RawMessage{"_rev": json.RawMessage(`"` + rev + `"`)}
	} else if err != nil {
		return false, err
	}
	var revID string
	var revisions struct {
		Start int      `json:"start"`
		IDs   []string `json:"ids"`
	}
	_ = json.Unmarshal(doc["_rev"], &revID)
	_ = json.Unmarshal(doc["_revisions"], &revisions)
	var history []string
	for i := 1; i < len(revisions.IDs) && revisions.Start-i > 0; i++ {
		history = append(history, fmt.Sprintf("%d-%s", revisions.Start-i, revisions.IDs[i]))
	}
	deleted = deleted || string(doc["_deleted"]) == "true"
	if raw, ok := doc["_attachments"]; ok {
		attachments := map[string]map[string]any{}
		if err := json.Unmarshal(raw, &attachments); err != nil {
			return false, err
		}
		for name, meta := range attachments {
			data, hasData := meta["data"].(string)
			digest, _ := meta["digest"].(string)
			if !hasData || digest == "" {
				continue
			}
			bytes, err := base64.StdEncoding.DecodeString(data)
			if err != nil {
				return false, fmt.Errorf("attachment %s: %w", name, err)
			}
			if err := r.storeAttachment(ctx, userID, digest, bytes); err != nil {
				return false, fmt.Errorf("attachment %s: %w", name, err)
			}
			delete(meta, "data")
			meta["stub"] = true
		}
		doc["_attachments"], _ = json.Marshal(attachments)
	}
	stripMeta(doc)
	body, _ := json.Marshal(doc)
	stored, err := r.put(ctx, userID, docID, revID, history, deleted, body)
	if err != nil || !stored {
		return false, err
	}
	return true, r.ingest(ctx, userID, docID, revID, deleted, body)
}
