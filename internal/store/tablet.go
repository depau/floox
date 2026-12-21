package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"time"

	"github.com/depau/floox/internal/web"
	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

type tabletKey struct{}
type tabletSession struct{ UserID, DeviceID, CSRF string }

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func jsonReply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// native answers the shop API under the cluster's shopBookUrl. Only the banner carries content:
// it opens the Floox Store in the shop WebView. Native search and modules stay empty.
func (s *Service) native(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/1/shop"), "/")
	switch {
	case p == "modules/withBanner" || p == "modules":
		data := map[string]any{"adv": map[string]any{}, "ebook": map[string]any{}, "onyx_book": map[string]any{}, "modules": []any{}}
		if p == "modules/withBanner" {
			if link, ok := s.issueLink(r); ok {
				base := strings.TrimRight(s.server.Config.PublicURL, "/")
				data["adv"] = map[string]any{"1": map[string]any{"id": 1, "relate_type": 2, "relate_link": link, "show_name": "Browse catalogues", "pic_address": base + "/store/banner.png", "module_id": "floox"}}
				data["modules"] = []any{map[string]any{"_id": "floox", "id": 1, "module_type": 3, "show_name": "Store", "items": []any{map[string]any{"id": 1, "type": "adv"}}}}
			}
		}
		jsonReply(w, map[string]any{"result_code": 0, "message": "", "data": data})
	case p == "channels/by/device":
		jsonReply(w, map[string]any{"result_code": 0, "message": "", "data": map[string]any{"rows": []any{}}})
	case strings.HasPrefix(p, "books/"):
		http.NotFound(w, r)
	default:
		jsonReply(w, map[string]any{"resultCode": 0, "message": "", "data": map[string]any{"items": []any{}, "page": 1, "pageSize": 0, "total": 0, "total_page": 0}})
	}
}
func (s *Service) issueLink(r *http.Request) (string, bool) {
	if s.Devices == nil {
		return "", false
	}
	if r.Header.Get("Mac") == "" && r.URL.Query().Get("mac") != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Mac", r.URL.Query().Get("mac"))
	}
	_, deviceID, ok := s.Devices.Authenticate(r)
	if !ok {
		return "", false
	}
	token := randomToken()
	if _, err := s.DB.ExecContext(r.Context(), "INSERT INTO store_links (token_hash, device_id, expires_at) VALUES (?, ?, ?)", web.TokenHash(token), deviceID, time.Now().Add(10*time.Minute).UnixMilli()); err != nil {
		s.logError("store link failed", err)
		return "", false
	}
	return strings.TrimRight(s.server.Config.PublicURL, "/") + "/store/t/" + token, true
}

// redeem consumes a single-use banner link and starts a tablet Store session.
func (s *Service) redeem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hash := web.TokenHash(r.PathValue("token"))
	var deviceID string
	err := s.DB.QueryRowContext(ctx, "DELETE FROM store_links WHERE token_hash = ? AND expires_at > ? RETURNING device_id", hash, time.Now().UnixMilli()).Scan(&deviceID)
	if err != nil {
		// The shop app caches the banner, so a second tap reuses a spent link;
		// the WebView still holds the session it started.
		if _, ok := s.session(r); ok {
			http.Redirect(w, r, "/store/t", 303)
			return
		}
		http.Error(w, "This link has expired. Open the Store again.", http.StatusGone)
		return
	}
	token := randomToken()
	expires := time.Now().Add(24 * time.Hour)
	if _, err = s.DB.ExecContext(ctx, "INSERT INTO store_sessions (token_hash, device_id, csrf, expires_at) VALUES (?, ?, ?, ?)", web.TokenHash(token), deviceID, randomToken(), expires.UnixMilli()); err != nil {
		http.Error(w, "Could not open the Store.", 500)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "floox_store", Value: token, Path: "/store/t", Expires: expires, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.server.Config.PublicURL, "https://")})
	http.Redirect(w, r, "/store/t", 303)
}
func (s *Service) tablet(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t, ok := s.session(r)
		if !ok {
			http.Error(w, "Open the Store from your tablet.", 401)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost {
			if r.ParseForm() != nil || subtle.ConstantTimeCompare([]byte(t.CSRF), []byte(r.PostForm.Get("csrf"))) != 1 {
				http.Error(w, "Invalid CSRF token.", 403)
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), tabletKey{}, &t)))
	})
}

// session is the tablet Store session named by the request's cookie.
func (s *Service) session(r *http.Request) (t tabletSession, ok bool) {
	c, err := r.Cookie("floox_store")
	if err != nil {
		return t, false
	}
	err = s.DB.QueryRowContext(r.Context(), "SELECT d.user_id, d.id, s.csrf FROM store_sessions s JOIN devices d ON d.id = s.device_id WHERE s.token_hash = ? AND s.expires_at > ?", web.TokenHash(c.Value), time.Now().UnixMilli()).Scan(&t.UserID, &t.DeviceID, &t.CSRF)
	return t, err == nil
}
func (s *Service) bannerImage(w http.ResponseWriter, r *http.Request) {
	small := image.NewGray(image.Rect(0, 0, 150, 50))
	draw.Draw(small, small.Bounds(), image.White, image.Point{}, draw.Src)
	for x := range 150 {
		small.SetGray(x, 0, color.Gray{})
		small.SetGray(x, 49, color.Gray{})
	}
	for y := range 50 {
		small.SetGray(0, y, color.Gray{})
		small.SetGray(149, y, color.Gray{})
	}
	d := font.Drawer{Dst: small, Src: image.Black, Face: basicfont.Face7x13}
	label := "Browse catalogues"
	d.Dot = fixed.P((150-d.MeasureString(label).Round())/2, 30)
	d.DrawString(label)
	big := image.NewGray(image.Rect(0, 0, 600, 200))
	draw.NearestNeighbor.Scale(big, big.Bounds(), small, small.Bounds(), draw.Src, nil)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_ = png.Encode(w, big)
}
