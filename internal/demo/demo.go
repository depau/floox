// Package demo seeds a demo account with synthetic data, written through the
// same paths tablets and the web use, and purges every demo account.
package demo

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/page/fixturegen"
	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/internal/stats"
	"github.com/depau/floox/internal/store"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const gutenberg = "https://www.gutenberg.org/ebooks.opds/"

// Env is what seeding and purging write through.
type Env struct {
	DB      *bun.DB
	Journal *journal.Journal
	Devices *device.Service
	DataDir string
	Dex     *auth.Dex // nil unless a bundled dex manages passwords
}

// Run is "floox demo seed|purge".
func Run(ctx context.Context, cfg config.Config, db *bun.DB, blobs blob.Store, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "seed" && args[0] != "purge" {
		return errors.New("usage: floox demo seed|purge")
	}
	e := Env{DB: db, Journal: journal.New(db), Devices: &device.Service{DB: db, Objects: blobs}, DataDir: cfg.DataDir}
	e.Journal.UseRevisions(replicator.New(db, blobs, e.Journal))
	if cfg.DexMode() {
		dex, err := auth.NewDex(cfg.DexGRPCAddr)
		if err != nil {
			return err
		}
		defer dex.Close()
		e.Dex = dex
	}
	if args[0] == "purge" {
		n, err := e.Purge(ctx)
		fmt.Fprintf(stdout, "purged %d demo accounts\n", n)
		return err
	}
	options := flag.NewFlagSet("demo seed", flag.ContinueOnError)
	email := options.String("email", "demo@floox.test", "Email address")
	name := options.String("name", "Demo Reader", "Display name")
	passwordFile := options.String("password-file", "", "Write the generated password to this file (mode 600) instead of stdout")
	if err := options.Parse(args[1:]); err != nil {
		return err
	}
	password, err := e.Seed(ctx, *email, *name)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, strings.ToLower(strings.TrimSpace(*email)))
	switch {
	case password == "":
	case *passwordFile == "":
		fmt.Fprintln(stdout, password)
	default:
		f, err := os.OpenFile(*passwordFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, password)
		return errors.Join(err, f.Chmod(0o600), f.Close())
	}
	return nil
}

// Seed creates the demo account and its library, notes and reading history.
// It refuses an email that already has an account. In dex mode it returns
// the generated password.
func (e Env) Seed(ctx context.Context, email, name string) (password string, err error) {
	if err = e.catalogue(ctx); err != nil {
		return "", err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	exists, err := e.DB.NewSelect().Model((*auth.User)(nil)).Where("email = ?", email).Exists(ctx)
	if err != nil {
		return "", err
	}
	if exists {
		return "", fmt.Errorf("demo: %s already has an account (floox demo purge removes demo accounts)", email)
	}
	user, err := auth.AddUser(ctx, e.DB, email, name, false)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, e.purge(context.WithoutCancel(ctx), user))
		}
	}()
	if _, err = e.DB.ExecContext(ctx, "UPDATE users SET demo = TRUE WHERE id = ?", user.ID); err != nil {
		return "", err
	}
	if e.Dex != nil {
		password = rand.Text()
		if err = e.Dex.CreatePassword(ctx, user, password); err != nil {
			return "", err
		}
	}
	return password, e.seed(ctx, user.ID)
}

func (e Env) catalogue(ctx context.Context) error {
	n, err := e.DB.NewSelect().Model((*store.Catalogue)(nil)).Where("url = ?", gutenberg).Count(ctx)
	if err != nil || n > 0 {
		return err
	}
	_, err = e.DB.NewInsert().Model(&store.Catalogue{ID: uuid.Must(uuid.NewV7()).String(), Name: "Project Gutenberg", URL: gutenberg, CreatedAt: time.Now().UnixMilli()}).Exec(ctx)
	return err
}

func newID() string { return strings.ReplaceAll(uuid.Must(uuid.NewV7()).String(), "-", "") }

// publish writes a native record <uid>#<id> into the user's scope.
func (e Env) publish(ctx context.Context, userID, uid, id, scope string, body map[string]any) error {
	body["uniqueId"] = id
	_, err := e.Journal.Publish(ctx, userID, uid+"#"+id, body, scope)
	return err
}

func (e Env) seed(ctx context.Context, userID string) error {
	uid, err := device.EnsureUID(ctx, e.DB, userID)
	if err != nil {
		return err
	}
	rng := mrand.New(mrand.NewPCG(13, 21)) // the same shapes on every seed
	now := time.Now()
	y, m, d := now.Date()
	first := time.Date(y, m, d, 0, 0, 0, 0, time.Local).AddDate(0, 0, -89) // 90 days, today included

	tablets := []device.Device{{Name: "Note Air 2 Plus", Model: "NoteAir2P"}, {Name: "Poke 5", Model: "Poke5P"}}
	for i := range tablets {
		mac := make([]byte, 6)
		rand.Read(mac)
		mac[0] = mac[0]&0xfc | 2 // locally administered
		t := &tablets[i]
		t.ID, t.UserID, t.Mac = uuid.Must(uuid.NewV7()).String(), userID, fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])
		t.Account = "device-" + newID() + "@floox.invalid"
		t.LoginHash, t.CompanionHash, t.RequestedChannels = device.TokenHash(rand.Text()), device.TokenHash(rand.Text()), "[]"
		t.CreatedAt, t.LastSeenAt = first.UnixMilli(), now.UnixMilli()
	}
	if _, err = e.DB.NewInsert().Model(&tablets).Exec(ctx); err != nil {
		return err
	}

	shelfIDs := make([]string, len(shelves))
	for i, name := range shelves {
		shelfIDs[i] = newID()
		if err = e.publish(ctx, userID, uid, shelfIDs[i], "READER_LIBRARY", map[string]any{"modeType": 3, "name": name, "status": 0, "fetchSource": 0, "createdAt": first.UnixMilli()}); err != nil {
			return err
		}
	}

	// NeoReader's readingStatus: 14 finished (2), 8 being read (1), the rest unread (0).
	states := make([]int, len(library))
	for rank, i := range rng.Perm(len(library)) {
		switch {
		case rank < 14:
			states[i] = 2
		case rank < 22:
			states[i] = 1
		}
	}
	shelf := books.New(e.DB, e.Journal, e.Devices)
	var events []stats.Event
	rows := make([]int64, len(tablets))
	finished, reading := 0, 0
	for i, t := range library {
		img, err := cover(t)
		if err != nil {
			return err
		}
		id, sum, err := e.addBook(ctx, shelf, userID, uid, t, img, shelfIDs[t.Shelf])
		if err != nil {
			return err
		}
		ev := stats.Event{UserID: userID, DocID: id, MD5: sum, Title: t.Title, Name: filename(t), Author: authors(t)}
		patch := map[string]any{"createdAt": first.AddDate(0, 0, -rng.IntN(60)).UnixMilli()}
		if states[i] == 0 {
			if err = e.publish(ctx, userID, uid, id, "READER_LIBRARY", patch); err != nil {
				return err
			}
			continue
		}

		// A finished book is read from its start day to the end; a book
		// being read gets a few pages most days until today.
		pages, from, perSession, skip := 150+rng.IntN(200), finished*5, [2]int{35, 70}, 0.3
		if states[i] == 1 {
			pages, from, perSession, skip = 300+rng.IntN(300), 58+reading*4, [2]int{8, 30}, 0.5
		}
		patch["createdAt"] = first.AddDate(0, 0, from-1-rng.IntN(20)).UnixMilli()
		read, last, annotated := 0, int64(0), false
		for day := from; day < 90 && read < pages; day++ {
			if day != from && !(day == 89 && states[i] == 1 && reading == 7) && rng.Float64() < skip {
				continue
			}
			n := min(perSession[0]+rng.IntN(perSession[1]-perSession[0]), pages-read)
			if states[i] == 1 {
				n = min(n, pages-1-read)
			}
			if n <= 0 {
				break
			}
			tablet := 0
			if rng.Float64() < 0.3 {
				tablet = 1
			}
			durations := make([]int64, n)
			var total int64
			for p := range durations {
				durations[p] = int64(40+rng.IntN(70)) * 1000
				total += durations[p]
			}
			at := first.AddDate(0, 0, day).Add(time.Duration(7+rng.IntN(14))*time.Hour + time.Duration(rng.IntN(60))*time.Minute).UnixMilli()
			if limit := now.Add(-15 * time.Minute).UnixMilli(); at+total > limit {
				at = limit - total
			}
			add := func(typ int, at, ms int64, extra func(*stats.Event)) {
				rows[tablet]++
				x := ev
				x.Mac, x.UUID, x.DeviceID, x.RowID = tablets[tablet].Mac, uuid.NewString(), tablets[tablet].ID, rows[tablet]
				x.Type, x.At, x.DurationMS, x.UpdatedAt = typ, at, ms, now.UnixMilli()
				if extra != nil {
					extra(&x)
				}
				events = append(events, x)
			}
			add(0, at, 0, nil)
			for _, ms := range durations {
				at += ms
				read++
				progress := fmt.Sprintf("%d/%d", read, pages)
				add(1, at, ms, func(x *stats.Event) { x.Progress = progress })
			}
			if !annotated {
				annotated = true
				note := ""
				if i%3 == 0 {
					note = "Opening line worth remembering."
				}
				add(2, at, 0, func(x *stats.Event) { x.OrgText, x.Note, x.Chapter, x.Position = t.Opening, note, t.Title, "1" })
				if err = e.publish(ctx, userID, uid, newID(), "READER_LIBRARY", map[string]any{"modeType": 1, "documentId": id, "title": t.Title,
					"quote": t.Opening, "note": note, "pageNumber": 1, "color": -256, "status": 0, "createdAt": at}); err != nil {
					return err
				}
			}
			if rng.Float64() < 0.25 {
				if err = e.publish(ctx, userID, uid, newID(), "READER_LIBRARY", map[string]any{"modeType": 2, "documentId": id,
					"title": fmt.Sprintf("Chapter %d", read/25+1), "pageNumber": read, "status": 0, "createdAt": at}); err != nil {
					return err
				}
			}
			last = at
		}
		patch["readingStatus"], patch["progress"], patch["lastAccess"] = 1, fmt.Sprintf("%d/%d", read, pages), last
		if states[i] == 1 {
			reading++
		} else {
			rows[0]++
			done := ev
			done.Mac, done.UUID, done.DeviceID, done.RowID = tablets[0].Mac, uuid.NewString(), tablets[0].ID, rows[0]
			done.Type, done.At, done.UpdatedAt = 6, last, now.UnixMilli()
			events = append(events, done)
			patch["readingStatus"] = 2
			finished++
		}
		if err = e.publish(ctx, userID, uid, id, "READER_LIBRARY", patch); err != nil {
			return err
		}
	}
	for len(events) > 0 {
		batch := events[:min(len(events), 500)]
		if _, err = e.DB.NewInsert().Model(&batch).Exec(ctx); err != nil {
			return err
		}
		events = events[len(batch):]
	}
	return e.notebooks(ctx, userID, uid)
}

func filename(t title) string { return t.Title + ".epub" }
func authors(t title) string  { raw, _ := json.Marshal([]string{t.Author}); return string(raw) }

// addBook publishes the book as a web upload does, with its metadata and
// shelf, then stores the file and the thumbnail a tablet would upload. It
// returns the book's id and the file's MD5.
func (e Env) addBook(ctx context.Context, s *books.Service, userID, uid string, t title, img []byte, shelf string) (string, string, error) {
	raw, err := epub(uuid.NewString(), t, img)
	if err != nil {
		return "", "", err
	}
	fp, err := books.Fingerprint(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", "", err
	}
	id, key, err := s.Publish(ctx, userID, books.NewBook{Title: t.Title, Author: t.Author, Filename: filename(t), Format: "epub", Size: int64(len(raw)), Fingerprint: fp, Shelf: shelf})
	if err == nil {
		err = e.Devices.PutObject(ctx, userID, key, "application/epub+zip", raw)
	}
	if err == nil {
		err = e.Devices.PutObject(ctx, userID, uid+"/reader/"+id+"/thumbnail/"+id+".png", "image/png", img)
	}
	sum := md5.Sum(raw)
	return id, hex.EncodeToString(sum[:]), err
}

// notebooks stores synthetic notebooks as a tablet syncs them (page objects,
// then the NOTE_TREE record) and renders every page into the Notes cache.
func (e Env) notebooks(ctx context.Context, userID, uid string) error {
	var ids []string
	for i, n := range notebooks {
		f := fixturegen.Notebook(int64(101+i), n.Pages)
		var body map[string]any
		if err := json.Unmarshal(f.Metadata, &body); err != nil {
			return err
		}
		id := newID()
		body["title"] = n.Title
		for _, key := range f.Keys {
			if err := e.Devices.PutObject(ctx, userID, uid+"/note/"+id+"/"+key, "", f.Assets[key]); err != nil {
				return err
			}
		}
		if err := e.publish(ctx, userID, uid, id, "NOTE_TREE", body); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	// Notes renders on its own journal and upload hooks; this process has
	// neither wired, so render through its page path directly.
	renderer := notes.Register(&web.Server{DB: e.DB, Mux: http.NewServeMux()}, nil, &device.Service{DB: e.DB, Objects: e.Devices.Objects}, e.Devices.Objects, e.DataDir)
	defer renderer.Close()
	for i, id := range ids {
		for p := 1; p <= notebooks[i].Pages; p++ {
			if _, err := renderer.PagePNG(ctx, userID, id, p, 468); err != nil {
				return err
			}
		}
	}
	return nil
}

// Purge deletes every demo account with all its rows, stored objects and
// rendered pages. Catalogues and other accounts stay.
func (e Env) Purge(ctx context.Context) (int, error) {
	var users []auth.User
	if err := e.DB.NewSelect().Model(&users).Where("demo = TRUE").Scan(ctx); err != nil {
		return 0, err
	}
	for i := range users {
		if err := e.purge(ctx, &users[i]); err != nil {
			return i, err
		}
	}
	return len(users), nil
}

func (e Env) purge(ctx context.Context, u *auth.User) error {
	if e.Dex != nil {
		if err := e.Dex.DeletePassword(ctx, u.Email); err != nil {
			return err
		}
	}
	var digests []string
	if err := e.DB.NewSelect().Table("objects").ColumnExpr("DISTINCT sha256").Where("user_id = ?", u.ID).Scan(ctx, &digests); err != nil {
		return err
	}
	// Every other user-scoped table cascades from users.
	err := e.DB.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, q := range []string{"DELETE FROM objects WHERE user_id = ?", "DELETE FROM store_entries WHERE owner_id = ?", "DELETE FROM users WHERE id = ?"} {
			if _, err := tx.ExecContext(ctx, q, u.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Object blobs are content-addressed ("boox/<sha256>", device.objectKey)
	// and shared between users.
	// ponytail: check-then-delete races a concurrent upload of the same bytes; refcount blobs if purge ever runs under load.
	for _, digest := range digests {
		shared, err := e.DB.NewSelect().Table("objects").Where("sha256 = ?", digest).Exists(ctx)
		if err == nil && !shared {
			err = e.Devices.Objects.Delete(ctx, "boox/"+digest)
		}
		if err != nil {
			return err
		}
	}
	// Replicator attachments are per user ("replicator/<user>/…").
	err = e.Devices.Objects.List(ctx, "replicator/"+u.ID+"/", func(key string, _ int64, _ time.Time) error {
		return e.Devices.Objects.Delete(ctx, key)
	})
	return errors.Join(err, os.RemoveAll(filepath.Join(e.DataDir, "cache", "pages", u.ID)))
}
