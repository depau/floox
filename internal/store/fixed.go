package store

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/opds"
	"github.com/uptrace/bun"
)

// setFixed takes the catalogues of the environment. One that an admin had
// already added by hand is taken over, with the books added from it.
func (s *Service) setFixed(ctx context.Context, list []config.Catalogue) {
	for _, c := range list {
		address, err := opds.ValidateURL(c.URL)
		if err != nil { // config.Load accepts valid ones only
			s.logError("catalogue skipped", err)
			continue
		}
		fixed := Catalogue{ID: c.ID, Name: c.Name, URL: address, Username: c.Username, Password: c.Password, Fixed: true}
		s.fixed = append(s.fixed, fixed)
		if err := s.takeOver(ctx, fixed); err != nil {
			s.logError("catalogue "+c.ID+": could not replace the one added in Settings", err)
		}
	}
}

func (s *Service) takeOver(ctx context.Context, fixed Catalogue) error {
	return s.DB.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var ids []string
		if err := tx.NewSelect().Model((*Catalogue)(nil)).Column("id").Where("url IN (?)", bun.In([]string{bare(fixed.URL), bare(fixed.URL) + "/"})).Scan(ctx, &ids); err != nil || len(ids) == 0 {
			return err
		}
		if _, err := tx.NewUpdate().Model((*ExternalBook)(nil)).Set("source_id = ?", fixed.ID).Where("source_id IN (?)", bun.In(ids)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*entryRow)(nil)).Where("source_id IN (?)", bun.In(ids)).Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewDelete().Model((*Catalogue)(nil)).Where("id IN (?)", bun.In(ids)).Exec(ctx)
		return err
	})
}

// bare drops a trailing slash, to tell whether two addresses are the same catalogue.
func bare(address string) string { return strings.TrimSuffix(address, "/") }

// catalogues lists the environment's and the admin's catalogues by name.
func (s *Service) catalogues(ctx context.Context) ([]Catalogue, error) {
	var list []Catalogue
	if err := s.DB.NewSelect().Model(&list).Scan(ctx); err != nil {
		return nil, err
	}
	list = append(list, s.fixed...)
	slices.SortFunc(list, func(a, b Catalogue) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return list, nil
}

// Host is what Settings shows of a fixed catalogue: its URL can hold a key.
func (c Catalogue) Host() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Host
}
