package page

import (
	"errors"
	"path"
)

// Complete returns an error unless every page can be read and every file the
// pages name is there: ink, images, text and page PDFs. keys lists the
// notebook's files. A missing template doesn't count; it is only ruling.
func Complete(meta Metadata, ids, keys []string, load Load) error {
	have := make(map[string]bool, len(keys))
	for _, key := range keys {
		have[key] = true
	}
	for _, id := range ids {
		var absent error // ShapePage only warns about some of them
		pg, _, err := ShapePage(meta, id, keys, func(key string) ([]byte, error) {
			raw, err := load(key)
			absent = errors.Join(absent, err)
			return raw, err
		})
		if err = errors.Join(err, absent); err != nil {
			return err
		}
		if b := pg.Background; b.isPDF() && !have[b.Path] && !have["note/templateRes/"+path.Base(b.Path)] {
			return unavailable("page PDF has not arrived", nil)
		}
		for _, s := range pg.Shapes {
			if s.ImagePath != "" && !have[s.ImagePath] {
				return unavailable("image has not arrived", nil)
			}
		}
	}
	return nil
}
