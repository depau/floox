package store

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/depau/floox/internal/kosync"
	"github.com/depau/floox/internal/opds"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
)

type uploadTarget struct {
	ID, Name string
	Selected bool
}
type sourcesData struct {
	Sources       []Source
	Edit          *Source
	New           bool
	Targets       []uploadTarget
	Error, Notice string
	// Server and Count list this server as the first, display-only source.
	Server string
	Count  int
}
type cataloguesData struct {
	Catalogues    []Catalogue
	Known         []knownCatalogue
	Edit          *Catalogue
	New           bool
	Error, Notice string
}

// knownCatalogue is a public catalogue that Settings can add in one click.
type knownCatalogue struct {
	Name, Language, URL string
	// Login says why it needs one; the admin then enters it in the form.
	Login string
}

var knownCatalogues = []knownCatalogue{
	{Name: "Project Gutenberg", Language: "Many languages", URL: "https://www.gutenberg.org/ebooks.opds/"},
	{Name: "Open Library", Language: "Many languages", URL: "https://openlibrary.org/opds"},
	{Name: "Wolne Lektury", Language: "Polish", URL: "https://wolnelektury.pl/opds/"},
	{Name: "Ebooks libres et gratuits", Language: "French", URL: "https://www.ebooksgratuits.com/opds/index.php"},
	{Name: "Standard Ebooks", Language: "English", URL: "https://standardebooks.org/feeds/opds", Login: "Needs a Patrons Circle membership"},
}

func (k knownCatalogue) Host() string { return strings.TrimPrefix(Catalogue{URL: k.URL}.Host(), "www.") }

func hasURL(list []Catalogue, address string) bool {
	return slices.ContainsFunc(list, func(c Catalogue) bool { return bare(c.URL) == bare(address) })
}

func newID() string                             { return uuid.Must(uuid.NewV7()).String() }
func checked(r *http.Request, name string) bool { return r.PostForm.Get(name) == "on" }
func (s *Service) seal(value, old string) (string, error) {
	if value == "" {
		return old, nil
	}
	return s.Sealer.Seal([]byte(value))
}

func (s *Service) sourcesPage(w http.ResponseWriter, r *http.Request) {
	s.renderSources(w, r, 200, "", "")
}
func (s *Service) renderSources(w http.ResponseWriter, r *http.Request, status int, message, notice string) {
	u := web.UserFrom(r.Context())
	data := sourcesData{Error: message, Notice: notice}
	if err := s.DB.NewSelect().Model(&data.Sources).Where("user_id = ?", u.ID).Order("name", "id").Scan(r.Context()); err != nil {
		http.Error(w, "Could not load sources.", 500)
		return
	}
	data.Server, data.Count = s.server.Config.PublicURL, len(data.Sources)+1
	// Only this server accepts tablet uploads until a source kind can authenticate uploads.
	data.Targets = []uploadTarget{{Name: "This server", Selected: true}}
	id := r.URL.Query().Get("edit")
	data.New = r.URL.Query().Get("new") == "1"
	if r.Method == http.MethodPost {
		id = r.PostForm.Get("id")
		data.New = id == ""
	}
	for i := range data.Sources {
		if data.Sources[i].ID == id {
			data.Edit = &data.Sources[i]
		}
	}
	if data.New {
		data.Edit = &Source{InLibrary: true, InStore: true}
	}
	if data.Edit != nil && r.Method == http.MethodPost {
		formSource(r, data.Edit)
	}
	web.Render(w, status, "sources", s.server.Page(r, "Library sources", "settings", data))
}
func formSource(r *http.Request, p *Source) {
	p.Name = strings.TrimSpace(r.PostForm.Get("name"))
	p.OpdsURL = strings.TrimSpace(r.PostForm.Get("opds_url"))
	p.Username = strings.TrimSpace(r.PostForm.Get("username"))
	p.InLibrary = checked(r, "in_library")
	p.InStore = checked(r, "in_store")
	p.KosyncEnabled = checked(r, "kosync_enabled")
	p.KosyncURL = strings.TrimSpace(r.PostForm.Get("kosync_url"))
	p.KosyncUsername = strings.TrimSpace(r.PostForm.Get("kosync_username"))
}
func (s *Service) saveSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := web.UserFrom(ctx)
	id := r.PostForm.Get("id")
	if r.PostForm.Get("action") == "upload_target" {
		if r.PostForm.Get("upload_target") != "" {
			s.renderSources(w, r, 400, "Choose where tablet uploads go.", "")
			return
		}
		if _, err := s.DB.NewUpdate().Table("users").Set("upload_target = NULL").Where("id = ?", u.ID).Exec(ctx); err != nil {
			http.Error(w, "Could not save.", 500)
			return
		}
		http.Redirect(w, r, "/settings/sources", 303)
		return
	}
	var p Source
	if id != "" {
		if err := s.DB.NewSelect().Model(&p).Where("id = ? AND user_id = ?", id, u.ID).Scan(ctx); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	if r.PostForm.Get("action") == "delete" {
		_, err := s.DB.NewDelete().Model((*ExternalBook)(nil)).Where("user_id = ? AND source_id = ?", u.ID, id).Exec(ctx)
		if err == nil {
			_, err = s.DB.NewDelete().Model((*entryRow)(nil)).Where("source_id = ?", id).Exec(ctx)
		}
		if err == nil {
			err = s.feeds.Forget(ctx, id)
		}
		if err == nil {
			_, err = s.DB.NewDelete().Model(&p).WherePK().Exec(ctx)
		}
		if err != nil {
			http.Error(w, "Could not delete source.", 500)
			return
		}
		http.Redirect(w, r, "/settings/sources", 303)
		return
	}
	formSource(r, &p)
	var err error
	if p.OpdsURL, err = opds.ValidateURL(p.OpdsURL); err != nil || p.Name == "" {
		s.renderSources(w, r, 400, "Enter a name and an OPDS URL.", "")
		return
	}
	if p.KosyncEnabled {
		if p.KosyncURL, err = kosync.ParseServerURL(p.KosyncURL); err != nil || p.KosyncUsername == "" {
			s.renderSources(w, r, 400, "Enter the kosync server URL and username.", "")
			return
		}
	}
	if p.PasswordEnc, err = s.seal(r.PostForm.Get("password"), p.PasswordEnc); err == nil {
		p.KosyncPasswordEnc, err = s.seal(r.PostForm.Get("kosync_password"), p.KosyncPasswordEnc)
	}
	if err != nil {
		http.Error(w, "Could not protect password.", 500)
		return
	}
	if p.KosyncEnabled && p.KosyncPasswordEnc == "" {
		s.renderSources(w, r, 400, "Enter the kosync password.", "")
		return
	}
	if r.PostForm.Get("action") == "test" {
		if err := s.testSource(ctx, p); err != nil {
			s.renderSources(w, r, 400, err.Error(), "")
			return
		}
		s.renderSources(w, r, 200, "", "Connection works.")
		return
	}
	if p.ID == "" {
		p.ID = newID()
		p.UserID = u.ID
		p.CreatedAt = time.Now().UnixMilli()
		_, err = s.DB.NewInsert().Model(&p).Exec(ctx)
	} else if _, err = s.DB.NewUpdate().Model(&p).WherePK().Exec(ctx); err == nil {
		// Feeds read with the old address or password are not this source's any more.
		err = s.feeds.Forget(ctx, p.ID)
	}
	if err != nil {
		http.Error(w, "Could not save source.", 500)
		return
	}
	if p.InLibrary {
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			if err := s.MirrorSource(s.ctx, p.ID); err != nil && !errors.Is(err, context.Canceled) {
				s.logError("source mirror failed", err)
			}
		}()
	}
	http.Redirect(w, r, "/settings/sources", 303)
}
func (s *Service) testSource(ctx context.Context, p Source) error {
	c, err := s.client(sourceProvider(p))
	if err != nil {
		return err
	}
	if _, err = c.Root(ctx); err != nil {
		return errors.New("Could not open the OPDS feed with these details.")
	}
	if p.KosyncEnabled {
		password, err := s.password(p.KosyncPasswordEnc)
		if err != nil {
			return err
		}
		k := kosync.New(p.KosyncURL, p.KosyncUsername, password)
		k.HTTP = s.HTTP
		if k.Authorize(ctx) != nil {
			return errors.New("The kosync server did not accept these details.")
		}
	}
	return nil
}
func (s *Service) testCatalogue(ctx context.Context, p Catalogue) error {
	c, err := s.client(catalogueProvider(p))
	if err != nil {
		return err
	}
	c.Cache = nil
	ctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	_, err = c.Root(ctx)
	return err
}

// feedProblem says why a feed didn't open, without its URL, which can hold a key.
func feedProblem(err error) string {
	var status *opds.StatusError
	var request *url.Error
	switch {
	case errors.As(err, &status):
		return "the server answered " + status.Status
	case errors.Is(err, context.DeadlineExceeded):
		return "the server took too long to answer"
	case errors.As(err, &request):
		return request.Err.Error()
	}
	return "the answer is not an OPDS feed"
}
func (s *Service) cataloguesPage(w http.ResponseWriter, r *http.Request) {
	s.renderCatalogues(w, r, 200, "", "")
}
func (s *Service) renderCatalogues(w http.ResponseWriter, r *http.Request, status int, message, notice string) {
	data := cataloguesData{Error: message, Notice: notice}
	var err error
	if data.Catalogues, err = s.catalogues(r.Context()); err != nil {
		http.Error(w, "Could not load catalogues.", 500)
		return
	}
	for _, k := range knownCatalogues {
		if !hasURL(data.Catalogues, k.URL) {
			data.Known = append(data.Known, k)
		}
	}
	id := r.URL.Query().Get("edit")
	data.New = r.URL.Query().Get("new") == "1"
	if r.Method == http.MethodPost {
		id = r.PostForm.Get("id")
		data.New = id == ""
	}
	for i := range data.Catalogues {
		if data.Catalogues[i].ID == id && !data.Catalogues[i].Fixed {
			data.Edit = &data.Catalogues[i]
		}
	}
	if data.New {
		data.Edit = &Catalogue{Name: r.URL.Query().Get("name"), URL: r.URL.Query().Get("url")}
	}
	if data.Edit != nil && r.Method == http.MethodPost {
		data.Edit.Name = strings.TrimSpace(r.PostForm.Get("name"))
		data.Edit.URL = strings.TrimSpace(r.PostForm.Get("url"))
		data.Edit.Username = strings.TrimSpace(r.PostForm.Get("username"))
	}
	web.Render(w, status, "catalogues", s.server.Page(r, "Store catalogues", "settings", data))
}
func (s *Service) saveCatalogue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PostForm.Get("id")
	var p Catalogue
	if id != "" {
		if err := s.DB.NewSelect().Model(&p).Where("id = ?", id).Scan(ctx); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
			} else {
				http.Error(w, "Could not load catalogue.", 500)
			}
			return
		}
	}
	if r.PostForm.Get("action") == "delete" {
		_, err := s.DB.NewDelete().Model((*entryRow)(nil)).Where("source_id = ?", id).Exec(ctx)
		if err == nil {
			_, err = s.DB.NewDelete().Model(&p).WherePK().Exec(ctx)
		}
		if err == nil {
			err = s.feeds.Forget(ctx, id)
		}
		if err != nil {
			http.Error(w, "Could not delete catalogue.", 500)
			return
		}
		http.Redirect(w, r, "/settings/catalogues", 303)
		return
	}
	var err error
	old := p
	p.Name = strings.TrimSpace(r.PostForm.Get("name"))
	p.Username = strings.TrimSpace(r.PostForm.Get("username"))
	if p.URL, err = opds.ValidateURL(strings.TrimSpace(r.PostForm.Get("url"))); err != nil || p.Name == "" {
		s.renderCatalogues(w, r, 400, "Enter a name and an OPDS URL.", "")
		return
	}
	if hasURL(s.fixed, p.URL) {
		s.renderCatalogues(w, r, 400, "The server already has this catalogue.", "")
		return
	}
	if p.PasswordEnc, err = s.seal(r.PostForm.Get("password"), p.PasswordEnc); err != nil {
		http.Error(w, "Could not protect password.", 500)
		return
	}
	// Renaming works while the catalogue is down.
	if p.URL != old.URL || p.Username != old.Username || p.PasswordEnc != old.PasswordEnc {
		if err := s.testCatalogue(ctx, p); err != nil {
			s.renderCatalogues(w, r, 400, "Could not open the OPDS feed: "+feedProblem(err)+".", "")
			return
		}
	}
	if p.ID == "" {
		p.ID = newID()
		p.CreatedAt = time.Now().UnixMilli()
		_, err = s.DB.NewInsert().Model(&p).Exec(ctx)
	} else if _, err = s.DB.NewUpdate().Model(&p).WherePK().Exec(ctx); err == nil {
		err = s.feeds.Forget(ctx, p.ID)
	}
	if err != nil {
		http.Error(w, "Could not save catalogue.", 500)
		return
	}
	http.Redirect(w, r, "/settings/catalogues", 303)
}
