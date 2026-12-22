package notes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/page"
	"github.com/depau/floox/internal/web"
)

var (
	errEncrypted  = errors.New("notes: encrypted notebook")
	errIncomplete = errors.New("notes: notebook files missing")
	errHad        = errors.New("notes: recipient has or had the notebook")
)

// sendNotices are the notebook page's answers to "Send to…".
var sendNotices = map[string]string{
	"sent-pdf":   "Sent. The PDF is in their Library.",
	"sent-copy":  "Sent. The copy is in their Notes.",
	"had":        "They have this notebook, or had it and deleted it, so an editable copy can't be sent. Send a PDF instead.",
	"has-pdf":    "They already have this PDF. Nothing was sent.",
	"person":     web.ErrNoPerson.Error(),
	"encrypted":  "This notebook is encrypted, so it can't be sent.",
	"incomplete": "Some of this notebook's files are missing or can't be read. Nothing was sent. Let the tablet finish syncing, then try again.",
	"too-big":    "The PDF is larger than 128 MiB. Nothing was sent.",
	"failed":     "Could not send this notebook. Try again later.",
}

func sendNotice(err error) string {
	for code, known := range map[string]error{"had": errHad, "has-pdf": books.ErrConflict, "person": web.ErrNoPerson,
		"encrypted": errEncrypted, "incomplete": errIncomplete, "too-big": books.ErrInvalid} {
		if errors.Is(err, known) {
			return code
		}
	}
	return "failed"
}

// send answers "Send to…" on the notebook page.
func (s *Service) send(w http.ResponseWriter, r *http.Request) {
	// The browser may give up on a long notebook; it is sent anyway.
	ctx, user, id := context.WithoutCancel(r.Context()), web.UserFrom(r.Context()).ID, r.PathValue("id")
	as := r.PostForm.Get("as")
	send := map[string]func(ctx context.Context, from, to, id string) error{"pdf": s.SendPDF, "copy": s.SendCopy}[as]
	if send == nil || s.Books == nil {
		http.Error(w, "Unknown action.", 400)
		return
	}
	notice := "sent-" + as
	if err := send(ctx, user, r.PostForm.Get("to"), id); errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		if notice = sendNotice(err); notice == "failed" || notice == "incomplete" {
			slog.Warn("sending a notebook failed", "error", err)
		}
	}
	http.Redirect(w, r, "/notes/"+url.PathEscape(id)+"?notice="+notice, http.StatusSeeOther)
}

// sendable is the notebook as it is now, unless it can't be sent to that person.
func (s *Service) sendable(ctx context.Context, from, to, id string) (snapshot, error) {
	n, err := s.snapshot(ctx, from, id)
	if err == nil && len(n.ids) == 0 {
		err = sql.ErrNoRows
	}
	if err == nil {
		err = web.CheckPerson(ctx, s.server.DB, from, to)
	}
	if err == nil && n.meta.Encryption.EncryptionType != 0 {
		err = errEncrypted
	}
	return n, err
}

// SendPDF puts the notebook's PDF in another user's library.
func (s *Service) SendPDF(ctx context.Context, from, to, id string) error {
	n, err := s.sendable(ctx, from, to, id)
	if err != nil {
		return err
	}
	f, _, err := s.pdf(n, true)
	if err != nil {
		return errors.Join(errIncomplete, err)
	}
	defer closeTemp(f)
	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	name := strings.ReplaceAll(filename(n.meta.Title), "#", "_")
	for len(name) > 200 {
		_, last := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-last]
	}
	return s.Books.SendFile(ctx, from, to, books.NewBook{Title: n.meta.Title, Filename: name + ".pdf"}, raw)
}

// SendCopy puts an editable copy of the notebook in another user's Notes. It
// keeps the notebook's ID, which its files name, so nobody can get it twice.
// The copy is stored completely or not at all, and shares the files' content.
func (s *Service) SendCopy(ctx context.Context, from, to, id string) error {
	n, err := s.sendable(ctx, from, to, id)
	if err != nil {
		return err
	}
	if err = page.Complete(n.meta, n.ids, n.keys, n.load); err != nil {
		return errors.Join(errIncomplete, err)
	}
	uid, err := device.EnsureUID(ctx, s.server.DB, to)
	if err != nil {
		return err
	}
	body, err := copyBody(n, uid)
	if err != nil {
		return err
	}
	notebook := n.meta.UniqueID
	prefix := uid + "/note/" + notebook + "/"
	return s.journal.Atomically(ctx, to, func(ctx context.Context) error {
		conn := db.Conn(ctx, s.server.DB)
		for _, table := range []string{"docs", "revs"} {
			had, err := conn.NewSelect().Table(table).Where("user_id = ? AND doc_id IN (?, ?)", to, notebook, uid+"#"+notebook).Exists(ctx)
			if err != nil {
				return err
			}
			if had {
				return errHad
			}
		}
		old, err := s.device.List(ctx, to, prefix)
		if err != nil {
			return err
		}
		if len(old) > 0 {
			return errHad
		}
		// A tablet may have uploaded since the pages were checked.
		now, err := s.device.List(ctx, from, n.prefix)
		if err != nil {
			return err
		}
		if !slices.Equal(now, n.objects) {
			return errIncomplete
		}
		if _, err = s.device.CopyObjects(ctx, from, n.prefix, to, prefix); err != nil {
			return err
		}
		if _, err = s.journal.Publish(ctx, to, notebook, body, "NOTE_TREE"); err != nil {
			return err
		}
		return web.RecordSent(ctx, conn, from, to, notebook)
	})
}

// copyBody is the notebook's record for a recipient with the native UID uid,
// without what belongs to the sender: the folder, the favourite mark, the link
// to a book or a day, and a cover picked from the sender's own images. Tags are
// separate records and stay behind.
func copyBody(n snapshot, uid string) (map[string]any, error) {
	raw := strings.NewReplacer(n.uid, uid, journal.ClusterLang(n.uid), journal.ClusterLang(uid)).Replace(n.raw)
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var body map[string]any
	if err := d.Decode(&body); err != nil {
		return nil, err
	}
	for _, key := range []string{"parentUniqueId", "favorite", "association", "associateDate", "groupId"} {
		delete(body, key)
	}
	if res, _ := body["thumbnailRes"].(map[string]any); res["type"] == json.Number("1") {
		delete(body, "thumbnailRes")
	}
	// The sender's document ID, revision and attachments.
	maps.DeleteFunc(body, func(key string, _ any) bool { return strings.HasPrefix(key, "_") })
	return body, nil
}
