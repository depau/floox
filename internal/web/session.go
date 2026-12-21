package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"github.com/depau/floox/internal/auth"
	"github.com/uptrace/bun"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Session struct {
	bun.BaseModel        `bun:"table:sessions"`
	IDHash               string `bun:",pk"`
	UserID, CSRF         string
	CreatedAt, ExpiresAt int64
	User                 *auth.User `bun:"-"`
}
type sessionKey struct{}

func SessionFrom(ctx context.Context) *Session { s, _ := ctx.Value(sessionKey{}).(*Session); return s }
func UserFrom(ctx context.Context) *auth.User {
	if s := SessionFrom(ctx); s != nil {
		return s.User
	}
	return nil
}
func TokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func (s *Server) CreateSession(ctx context.Context, w http.ResponseWriter, user *auth.User) error {
	raw := auth.RandomToken()
	now := time.Now()
	expires := now.Add(30 * 24 * time.Hour)
	session := &Session{IDHash: TokenHash(raw), UserID: user.ID, CSRF: auth.RandomToken(), CreatedAt: now.UnixMilli(), ExpiresAt: expires.UnixMilli()}
	if _, err := s.DB.NewInsert().Model(session).Exec(ctx); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: "floox_session", Value: raw, Path: "/", HttpOnly: true, Secure: s.Config.SecureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 3600, Expires: expires})
	return nil
}

func (s *Server) Sessions(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("floox_session"); err == nil {
			session := new(Session)
			err = s.DB.NewSelect().Model(session).Where("id_hash = ? AND expires_at > ?", TokenHash(cookie.Value), time.Now().UnixMilli()).Scan(r.Context())
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "Could not load session.", 500)
				return
			}
			if err == nil {
				session.User = new(auth.User)
				err = s.DB.NewSelect().Model(session.User).Where("id = ?", session.UserID).Scan(r.Context())
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					http.Error(w, "Could not load account.", 500)
					return
				}
				if err == nil {
					r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, session))
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Require protects browser routes; feature API routes choose their own auth.
func (s *Server) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := SessionFrom(r.Context())
		if session == nil {
			target := "/login"
			if r.Method == http.MethodGet {
				target += "?next=" + url.QueryEscape(r.URL.RequestURI())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost {
			var err error
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				err = r.ParseMultipartForm(1 << 20)
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
			} else {
				err = r.ParseForm()
			}
			if err != nil {
				http.Error(w, "Invalid form.", 400)
				return
			}
			if session.CSRF == "" || subtle.ConstantTimeCompare([]byte(session.CSRF), []byte(r.PostForm.Get("csrf"))) != 1 {
				http.Error(w, "Invalid CSRF token.", 403)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) Admin(next http.Handler) http.Handler {
	return s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !UserFrom(r.Context()).IsAdmin {
			http.Error(w, "Administrator access required.", 403)
			return
		}
		next.ServeHTTP(w, r)
	}))
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if _, err := s.DB.NewDelete().Model((*Session)(nil)).Where("id_hash = ?", SessionFrom(r.Context()).IDHash).Exec(r.Context()); err != nil {
		http.Error(w, "Could not sign out.", 500)
		return
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login", 303)
}
func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "floox_session", Path: "/", HttpOnly: true, Secure: s.Config.SecureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
}
