// Public links behind the tablet's "QR Code" share button. The tablet uploads
// the file to <uid>/share/ first, then asks for a link to it.
package device

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

// shareTTL is the longest a link lives, and how long shared files are kept.
const shareTTL = 24 * time.Hour

var (
	errInvalidShare = errors.New("invalid share request")
	errShareMissing = errors.New("shared file not stored")
)

type shareLink struct {
	bun.BaseModel `bun:"table:share_links"`
	TokenHash     string `bun:",pk"`
	UserID        string
	NativeKey     string
	SHA256        string `bun:"sha256"`
	Bytes         int64
	ExpiresAt     int64
}

// share makes a link to a file the tablet has just uploaded.
func (s *Service) share(r *http.Request, userID, uid string) (any, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, 65536)
	if r.ParseForm() != nil {
		return nil, errInvalidShare
	}
	key := r.PostForm.Get("key")
	name, own := strings.CutPrefix(key, uid+"/share/")
	if !own || name == "" || strings.Contains(name, "/") || !nativeKey(key, uid) || r.PostForm.Get("bucket") != Bucket(uid) {
		return nil, errInvalidShare
	}
	const most = int64(shareTTL / time.Second)
	seconds := most
	if v := r.PostForm.Get("expires"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return nil, errInvalidShare
		}
		seconds = min(n, most)
	}
	t := token()
	result, err := s.DB.ExecContext(r.Context(), `INSERT INTO share_links (token_hash, user_id, native_key, sha256, bytes, expires_at)
 SELECT ?, user_id, native_key, sha256, bytes, ? FROM objects WHERE user_id = ? AND native_key = ?`,
		TokenHash(t), nowMillis()+seconds*1000, userID, key)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, errShareMissing
	}
	return map[string]string{"url": strings.TrimRight(s.ClusterConfig.PublicURL, "/") + "/s/" + t}, nil
}

// sharedFile serves a link to anyone who has it. The file is user content on
// Floox's own origin, so browsers must only ever save it.
func (s *Service) sharedFile(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex")
	link := new(shareLink)
	err := s.DB.NewSelect().Model(link).Where("token_hash = ? AND expires_at > ?", TokenHash(r.PathValue("token")), nowMillis()).Scan(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		web.Render(w, 404, "share_gone", &web.Page{Title: "Link not available", Static: s.server.Static, Bare: true})
		return
	}
	var body io.ReadCloser
	if err == nil {
		body, err = s.Objects.Open(r.Context(), objectKey(link.UserID, link.SHA256))
	}
	if err != nil {
		s.logger().Error("shared file", "error", err)
		http.Error(w, "Could not load the file.", 503)
		return
	}
	defer body.Close()
	name := path.Base(link.NativeKey)
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Type", shareType(name))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("Content-Length", strconv.FormatInt(link.Bytes, 10))
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, body)
	}
}

// shareType covers what the tablet exports; BOOX's .note has no type of its own.
func shareType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// shares lists the user's live links for the Account page.
func (s *Service) shares(ctx context.Context, userID string, loc *time.Location) ([]web.Share, error) {
	var links []shareLink
	if err := s.DB.NewSelect().Model(&links).Where("user_id = ? AND expires_at > ?", userID, nowMillis()).
		Order("expires_at DESC", "token_hash").Scan(ctx); err != nil {
		return nil, err
	}
	out := make([]web.Share, len(links))
	for i, l := range links {
		out[i] = web.Share{ID: l.TokenHash, Name: path.Base(l.NativeKey), Expires: time.UnixMilli(l.ExpiresAt).In(loc).Format("2 Jan, 15:04")}
	}
	return out, nil
}

func (s *Service) stopSharing(w http.ResponseWriter, r *http.Request) {
	if _, err := s.DB.NewDelete().Model((*shareLink)(nil)).
		Where("token_hash = ? AND user_id = ?", r.PostForm.Get("id"), web.UserFrom(r.Context()).ID).Exec(r.Context()); err != nil {
		http.Error(w, "Could not stop sharing.", 500)
		return
	}
	http.Redirect(w, r, "/settings/account", 303)
}

// sweepShares deletes expired links, and shared files older than a day that no
// link names any more, including those of attempts that never got a link. The
// blob GC then removes their content.
func (s *Service) sweepShares(ctx context.Context) error {
	now := time.Now()
	if _, err := s.DB.NewDelete().Model((*shareLink)(nil)).Where("expires_at <= ?", now.UnixMilli()).Exec(ctx); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM objects WHERE updated_at < ?
 AND EXISTS (SELECT 1 FROM users u WHERE u.id = objects.user_id AND substr(objects.native_key, 1, length(u.boox_uid) + 7) = u.boox_uid || '/share/')
 AND NOT EXISTS (SELECT 1 FROM share_links l WHERE l.user_id = objects.user_id AND l.native_key = objects.native_key)`,
		now.Add(-shareTTL).UnixMilli())
	return err
}
