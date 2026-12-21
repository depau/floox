package device

import (
	"context"
	"io/fs"
	"net/http"
	"strings"

	"github.com/uptrace/bun"
)

// maxNotes bounds the ids, and the files, of one request.
const maxNotes = 400

type notesInput struct {
	IDs    []string `json:"ids"`    // notebooks and folders
	Files  []string `json:"files"`  // "<notebook>/shape/<name>.zip"
	Finish bool     `json:"finish"` // tell the user's other tablets once all is here
}

type notesReply struct {
	Deleted []string `json:"deleted"` // in the recycle bin or gone for good
	Absent  []string `json:"absent"`  // no live record yet
	Missing []string `json:"missing"` // files not uploaded yet
}

func (in notesInput) valid(uid string) bool {
	if len(in.IDs) > maxNotes || len(in.Files) > maxNotes {
		return false
	}
	for _, id := range in.IDs {
		if id == "" || len(id) > 128 || strings.ContainsAny(id, "/\\\x00\r\n") {
			return false
		}
	}
	for _, file := range in.Files {
		if !fs.ValidPath(file) || !strings.Contains(file, "/") || !nativeKey(uid+"/note/"+file, uid) {
			return false
		}
	}
	return true
}

// notes tells the companion how much of the notes it moves to this account is
// on the server, and what the account already deleted.
func (s *Service) notes(w http.ResponseWriter, r *http.Request, userID, uid string) {
	var in notesInput
	if decode(r, &in) != nil || !in.valid(uid) {
		reply(w, 400, map[string]string{"error": "invalid notes"})
		return
	}
	out, err := s.checkNotes(r.Context(), userID, uid, in)
	if err != nil {
		s.failure(w, "notes", err)
		return
	}
	reply(w, 200, out)
}

func (s *Service) checkNotes(ctx context.Context, userID, uid string, in notesInput) (notesReply, error) {
	out := notesReply{Deleted: []string{}, Absent: []string{}, Missing: []string{}}
	deleted, live := map[string]bool{}, map[string]string{} // live: id to type
	if len(in.IDs) > 0 {
		// Tablets name the record after the notebook, or "<uid>#<notebook>".
		docIDs := make([]string, 0, 2*len(in.IDs))
		for _, id := range in.IDs {
			docIDs = append(docIDs, id, uid+"#"+id)
		}
		var rows []struct {
			DocID, Type, Status string
			Deleted             bool
		}
		// A tombstone can lack everything but its id.
		if err := s.DB.NewSelect().TableExpr("docs").Column("doc_id", "type", "status", "deleted").
			Where("user_id = ? AND doc_id IN (?)", userID, bun.In(docIDs)).
			Where("deleted OR (db_id = ? AND type IN ('0', '1'))", uid+"-NOTE_TREE").
			Scan(ctx, &rows); err != nil {
			return out, err
		}
		for _, row := range rows {
			id := strings.TrimPrefix(row.DocID, uid+"#")
			switch {
			case row.Deleted || row.Status == "0" || row.Status == "2":
				deleted[id] = true
			case row.Status == "1":
				live[id] = row.Type
			}
		}
	}
	for _, id := range in.IDs {
		if deleted[id] {
			out.Deleted = append(out.Deleted, id)
		} else if _, ok := live[id]; !ok {
			out.Absent = append(out.Absent, id)
		}
	}
	prefix := uid + "/note/"
	if len(in.Files) > 0 {
		keys := make([]string, len(in.Files))
		for i, file := range in.Files {
			keys[i] = prefix + file
		}
		var rows []string
		if err := s.DB.NewSelect().TableExpr("objects").Column("native_key").
			Where("user_id = ? AND native_key IN (?)", userID, bun.In(keys)).Scan(ctx, &rows); err != nil {
			return out, err
		}
		held := map[string]bool{}
		for _, key := range rows {
			held[key] = true
		}
		for i, key := range keys {
			if !held[key] {
				out.Missing = append(out.Missing, in.Files[i])
			}
		}
	}
	if !in.Finish || len(out.Deleted)+len(out.Absent)+len(out.Missing) > 0 {
		return out, nil
	}
	notebooks := map[string]int64{}
	for id, kind := range live {
		if kind == "1" {
			notebooks[id] = 0
		}
	}
	if len(notebooks) == 0 {
		return out, nil
	}
	objects, err := s.List(ctx, userID, prefix)
	if err != nil {
		return out, err
	}
	for _, o := range objects {
		id, _, _ := strings.Cut(strings.TrimPrefix(o.Key, prefix), "/")
		if newest, ok := notebooks[id]; ok {
			notebooks[id] = max(newest, o.UpdatedAt)
		}
	}
	return out, s.CommitNotes(ctx, userID, notebooks)
}
