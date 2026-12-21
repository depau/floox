package device

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/web"
)

func TestDevicesPageInBrowserZone(t *testing.T) {
	ctx := context.Background()
	s := &Service{DB: dbtest.Open(t)}
	srv := &web.Server{DB: s.DB, Config: config.Config{PublicURL: "https://floox.test"}, Mux: http.NewServeMux()}
	s.Register(srv)
	s.Backups = func(_ context.Context, _ string, loc *time.Location) ([]Backup, error) {
		return []Backup{{ID: "b1", Tablet: "Old Air", Taken: "backup in " + loc.String(), Size: "2.0 MB"}}, nil
	}
	user, err := auth.AddUser(ctx, s.DB, "reader@floox.test", "Reader", false)
	if err != nil {
		t.Fatal(err)
	}
	userID := user.ID
	rec := httptest.NewRecorder()
	if err = srv.CreateSession(ctx, rec, user); err != nil {
		t.Fatal(err)
	}
	session := rec.Result().Cookies()[0]
	paired := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC).UnixMilli()
	seen := time.Date(2026, 12, 21, 15, 47, 0, 0, time.UTC).UnixMilli()
	d := Device{ID: "dev-1", UserID: userID, Name: "Note Air 2 Plus", Mac: "mac-1", Account: "acct", LoginHash: "x", CompanionHash: "y", CreatedAt: paired, LastSeenAt: seen}
	if _, err = s.DB.NewInsert().Model(&d).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	for tz, want := range map[string]string{
		"Europe/Rome":           "Paired 1 Jan 2027 · last sync 21 Dec, 16:47",
		strings.Repeat("A", 65): "Paired " + time.UnixMilli(paired).Format("2 Jan 2006") + " · last sync " + time.UnixMilli(seen).Format("2 Jan, 15:04"),
	} {
		r := httptest.NewRequest("GET", "/settings/devices", nil)
		r.AddCookie(session)
		r.AddCookie(&http.Cookie{Name: "floox_tz", Value: tz})
		w := httptest.NewRecorder()
		srv.Sessions(srv.Mux).ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("floox_tz=%s: %d, want %q in %s", tz, w.Code, want, w.Body)
		}
		if tz == "Europe/Rome" && (!strings.Contains(w.Body.String(), "backup in Europe/Rome") || !strings.Contains(w.Body.String(), "Old Air · no longer paired · 2.0 MB")) {
			t.Fatalf("backups missing in %s", w.Body)
		}
	}
}
