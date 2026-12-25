// Package store connects OPDS libraries and catalogues to the native BOOX library.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

type Source struct {
	bun.BaseModel                                `bun:"table:sources"`
	ID                                           string `bun:",pk"`
	UserID, Name, OpdsURL, Username, PasswordEnc string
	InLibrary, InStore, KosyncEnabled            bool
	KosyncURL, KosyncUsername, KosyncPasswordEnc string
	CreatedAt                                    int64
}
type Catalogue struct {
	bun.BaseModel                    `bun:"table:catalogues"`
	ID                               string `bun:",pk"`
	Name, URL, Username, PasswordEnc string
	CreatedAt                        int64
	// Password and Fixed belong to catalogues set by the environment, which are
	// not in the database.
	Password string `bun:"-"`
	Fixed    bool   `bun:"-"`
}
type ExternalBook struct {
	bun.BaseModel                                                     `bun:"table:external_books"`
	ID                                                                string `bun:",pk"`
	UserID, SourceID, OpdsID, Title, Author, Fingerprint, KoreaderMD5 string
	Size                                                              int64
	Format, DownloadURL, DocID, OssKey                                string
	AddedAt                                                           int64
}
type entryRow struct {
	bun.BaseModel                                 `bun:"table:store_entries"`
	ID                                            string `bun:",pk"`
	SourceID, OwnerID, OpdsID, MatchKey, Metadata string
}
type provider struct{ ID, Name, URL, Username, Password, PasswordEnc, OwnerID string }

// progressDelay is the kosync debounce; tests shorten it.
var progressDelay = 30 * time.Second

// warmDelay is how long after start the Store landing page is first warmed.
var warmDelay = 10 * time.Second

type Service struct {
	fixed    []Catalogue // set by the environment
	DB       *bun.DB
	Books    *books.Service
	Devices  *device.Service
	Sealer   *config.Sealer
	HTTP     *http.Client
	server   *web.Server
	journal  *journal.Journal
	ctx      context.Context
	cancel   context.CancelFunc
	workers  sync.WaitGroup
	mirrorMu sync.Mutex
	feeds    *opds.Cache

	refreshMu sync.Mutex
	refreshed map[string]time.Time
}

// Register installs browser settings, the Store and the tablet WebView entry point.
func Register(srv *web.Server, b *books.Service, j *journal.Journal, d *device.Service, sealer *config.Sealer) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{DB: srv.DB, Books: b, Devices: d, Sealer: sealer, HTTP: &http.Client{Transport: stallTransport{http.DefaultTransport, stallTimeout}}, server: srv, journal: j, ctx: ctx, cancel: cancel, feeds: opds.NewCache(256, 16<<20)}
	s.feeds.DB = srv.DB
	s.setFixed(ctx, srv.Config.Catalogues)
	srv.Register(web.RailItem{Key: "store", Label: "Store", URL: "/store"})
	srv.RegisterSetting(web.Setting{Label: "Library sources", URL: "/settings/sources", Order: 20})
	srv.RegisterSetting(web.Setting{Label: "Store catalogues", URL: "/settings/catalogues", Admin: true, Order: 60})
	srv.Mux.Handle("GET /settings/sources", srv.Require(http.HandlerFunc(s.sourcesPage)))
	srv.Mux.Handle("POST /settings/sources", srv.Require(http.HandlerFunc(s.saveSource)))
	srv.Mux.Handle("GET /settings/catalogues", srv.Admin(http.HandlerFunc(s.cataloguesPage)))
	srv.Mux.Handle("POST /settings/catalogues", srv.Admin(http.HandlerFunc(s.saveCatalogue)))
	srv.Mux.Handle("GET /store", srv.Require(http.HandlerFunc(s.storePage)))
	srv.Mux.Handle("GET /store/book/{id}", srv.Require(http.HandlerFunc(s.bookPage)))
	srv.Mux.Handle("POST /store/book/{id}", srv.Require(http.HandlerFunc(s.addBook)))
	srv.Mux.Handle("GET /store/added/{id}", srv.Require(http.HandlerFunc(s.bookPage)))
	srv.Mux.Handle("GET /store/cover/{id}", srv.Require(http.HandlerFunc(s.coverImage)))
	srv.Mux.HandleFunc("GET /store/t/{token}", s.redeem)
	for _, route := range []struct {
		pattern string
		fn      http.HandlerFunc
	}{
		{"GET /store/t", s.storePage}, {"GET /store/t/book/{id}", s.bookPage}, {"POST /store/t/book/{id}", s.addBook}, {"GET /store/t/added/{id}", s.bookPage}, {"GET /store/t/cover/{id}", s.coverImage},
	} {
		srv.Mux.Handle(route.pattern, s.tablet(route.fn))
	}
	for _, path := range []string{"modules", "modules/withBanner", "modules/{id}", "search", "search/key_word", "books/{id}", "channels/by/device"} {
		srv.Mux.HandleFunc("GET /api/1/shop/"+path, s.native)
	}
	srv.Mux.Handle("GET /store/banners/", bannerFiles)
	if d != nil {
		d.SetObjectSource(s.OpenExternal)
		d.SetObjectLister(s.ListExternal)
	}
	if j != nil {
		s.watchProgress(j, progressDelay)
	}
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			if err := s.dropCopies(ctx, time.Now()); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("deleting old book copies failed", "error", err)
			}
			if err := s.MirrorAll(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("library mirror failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		next := time.NewTimer(warmDelay)
		defer next.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-next.C:
			}
			if err := s.Warm(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("warming the Store failed", "error", err)
			}
			next.Reset(15 * time.Minute)
		}
	}()
	return s
}
func (s *Service) logError(msg string, err error) { slog.Error(msg, "error", err) }
func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
		s.workers.Wait()
		s.feeds.Close()
	}
}
func (s *Service) password(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	b, err := s.Sealer.Open(enc)
	return string(b), err
}
func (s *Service) client(p provider) (*opds.Client, error) {
	password := p.Password
	if p.PasswordEnc != "" {
		var err error
		if password, err = s.password(p.PasswordEnc); err != nil {
			return nil, err
		}
	}
	c := opds.New(p.URL, p.Username, password)
	c.HTTP = s.HTTP
	c.Cache = s.feeds
	c.Scope = p.ID
	return c, nil
}
func sourceProvider(p Source) provider {
	return provider{ID: p.ID, Name: p.Name, URL: p.OpdsURL, Username: p.Username, PasswordEnc: p.PasswordEnc, OwnerID: p.UserID}
}
func catalogueProvider(p Catalogue) provider {
	return provider{ID: p.ID, Name: p.Name, URL: p.URL, Username: p.Username, Password: p.Password, PasswordEnc: p.PasswordEnc}
}
func (s *Service) providers(ctx context.Context, userID string) ([]provider, error) {
	var sources []Source
	if err := s.DB.NewSelect().Model(&sources).Where("user_id = ? AND in_store = ?", userID, true).Order("name", "id").Scan(ctx); err != nil {
		return nil, err
	}
	catalogues, err := s.catalogues(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]provider, 0, len(sources)+len(catalogues))
	for _, p := range sources {
		out = append(out, sourceProvider(p))
	}
	for _, p := range catalogues {
		out = append(out, catalogueProvider(p))
	}
	return out, nil
}
func (s *Service) provider(ctx context.Context, userID, id string) (provider, error) {
	var source Source
	err := s.DB.NewSelect().Model(&source).Where("id = ? AND user_id = ?", id, userID).Scan(ctx)
	if err == nil {
		return sourceProvider(source), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return provider{}, err
	}
	for _, c := range s.fixed {
		if c.ID == id {
			return catalogueProvider(c), nil
		}
	}
	var catalogue Catalogue
	err = s.DB.NewSelect().Model(&catalogue).Where("id = ?", id).Scan(ctx)
	return catalogueProvider(catalogue), err
}
func (s *Service) cached(ctx context.Context, userID, id string) (entryRow, opds.Entry, provider, error) {
	var row entryRow
	var entry opds.Entry
	err := s.DB.NewSelect().Model(&row).Where("id = ? AND (owner_id = '' OR owner_id = ?)", id, userID).Scan(ctx)
	if err != nil {
		return row, entry, provider{}, err
	}
	p, err := s.provider(ctx, userID, row.SourceID)
	if err != nil {
		return row, entry, p, err
	}
	err = json.Unmarshal([]byte(row.Metadata), &entry)
	return row, entry, p, err
}

// ListExternal lists external books' OSS keys for the device OSS listing.
func (s *Service) ListExternal(ctx context.Context, userID, prefix, marker string, limit int) ([]device.ListedObject, error) {
	var books []ExternalBook
	q := s.DB.NewSelect().Model(&books).Where("user_id = ? AND oss_key <> '' AND substr(oss_key, 1, ?) = ?", userID, len(prefix), prefix).Order("oss_key").Limit(int64(limit))
	if marker != "" {
		q = q.Where("oss_key > ?", marker)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	out := make([]device.ListedObject, len(books))
	for i, b := range books {
		out[i] = device.ListedObject{Key: b.OssKey, Size: b.Size, Modified: b.AddedAt, ETag: strings.ToUpper(b.Fingerprint)}
	}
	return out, nil
}

// OpenExternal is the device OSS fallback. A book added in the last day is served
// from its copy; every other open fetches fresh bytes from the source.
func (s *Service) OpenExternal(ctx context.Context, userID, key string) (io.ReadCloser, int64, string, bool, error) {
	var b ExternalBook
	err := s.DB.NewSelect().Model(&b).Where("user_id = ? AND oss_key = ?", userID, key).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, "", false, nil
	}
	if err != nil {
		return nil, 0, "", true, err
	}
	if body, ok := s.openCopy(ctx, b.DocID); ok {
		return body, b.Size, "application/octet-stream", true, nil
	}
	download, err := s.download(ctx, b)
	if err != nil {
		return nil, 0, "", true, err
	}
	return download.Body, download.Size, download.ContentType, true, nil
}

// download opens a book's file on its source. The link comes from the entry as
// last read: BookOrbit signs links, and they stop working when a file changes.
func (s *Service) download(ctx context.Context, b ExternalBook) (*opds.DownloadResult, error) {
	p, err := s.provider(ctx, b.UserID, b.SourceID)
	if err != nil {
		return nil, err
	}
	c, err := s.client(p)
	if err != nil {
		return nil, err
	}
	link := b.DownloadURL
	if _, e, _, err := s.cached(ctx, b.UserID, entryID(b.SourceID, b.OpdsID)); err == nil && len(e.Acquisitions) > 0 {
		link = e.Acquisitions[fileOf(e, b)].Href
	}
	return c.Download(ctx, link)
}
