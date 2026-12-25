package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/depau/floox/internal/ai"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/companion"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/demo"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/extras"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/mcp"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/replicator"
	"github.com/depau/floox/internal/stats"
	"github.com/depau/floox/internal/store"
	"github.com/depau/floox/internal/web"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // browser zones (web.Location) load in images without zoneinfo
)

func main() {
	if strings.EqualFold(os.Getenv("FLOOX_LOG_LEVEL"), "debug") {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	if err := run(os.Args[1:]); err != nil {
		slog.Error("floox", "error", err)
		os.Exit(1)
	}
}
func run(args []string) (err error) {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if args[0] == "healthcheck" {
		return healthcheck()
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.AllInOne {
		syscall.Umask(0o077) // dex.db holds password hashes and signing keys
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	database, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close()
	if err = db.Migrate(ctx, database); err != nil {
		return err
	}
	switch args[0] {
	case "serve":
		if cfg.AllInOne {
			var stopDex func() error
			if ctx, stopDex, err = startDex(ctx, cfg); err != nil {
				return err
			}
			defer func() { err = cmp.Or(stopDex(), err) }()
		}
		var dex *auth.Dex
		if cfg.DexMode() {
			if dex, err = auth.NewDex(cfg.DexGRPCAddr); err != nil {
				return err
			}
			defer dex.Close()
			if err = dex.Wait(ctx); err != nil {
				slog.Warn("dex is not answering", "address", cfg.DexGRPCAddr, "error", err)
			}
		}
		if err = auth.Bootstrap(ctx, database, dex, cfg); err != nil {
			return err
		}
		sealer, err := config.LoadSealer(cfg.DataDir)
		if err != nil {
			return err
		}
		webServer, err := web.New(ctx, cfg, database, sealer)
		if err != nil {
			return err
		}
		defer webServer.Close()
		journalLoop := journal.New(database)
		blobs, err := blobStore(cfg)
		if err != nil {
			return err
		}
		webServer.Blobs = blobs
		peer := replicator.New(database, blobs, journalLoop)
		journalLoop.UseRevisions(peer)
		deviceService := &device.Service{
			ClusterConfig: device.ClusterConfig{PublicURL: cfg.PublicURL},
			DB:            database,
			Objects:       blobs,
			Logger:        slog.Default(),
			Replicator:    peer.Serve,
			CommitNotes:   journalLoop.CommitNotes,
			AttachmentGC:  peer.GCSweep,
		}
		deviceService.Register(webServer)
		deviceService.StartGC(ctx)
		noteService := notes.Register(webServer, journalLoop, deviceService, blobs, cfg.DataDir)
		defer noteService.Close()
		bookService := books.Register(webServer, journalLoop, deviceService)
		noteService.Books = bookService
		mcp.Register(webServer, bookService, noteService)
		stats.Register(webServer, deviceService).CoverURL = bookService.CoverURL
		defer store.Register(webServer, bookService, journalLoop, deviceService, sealer).Close()
		extrasService := extras.Register(webServer, deviceService, blobs, sealer, journalLoop)
		go func() {
			if n, err := peer.Reproject(ctx); n > 0 || err != nil {
				slog.Info("repaired documents the web had missed", "count", n, "error", err)
			}
			if err := extrasService.SyncTranslate(ctx); err != nil {
				slog.Error("updating the tablets' translation engines failed", "error", err)
			}
		}()
		ai.Register(webServer, deviceService)
		companion.Register(webServer)
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// OSS bucket operations use the same root path as the browser UI.
			if device.IsOSS(r) {
				deviceService.ServeLogged(w, r)
				return
			}
			webServer.ServeHTTP(w, r)
		})
		server := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
		done := make(chan error, 1)
		go func() { done <- server.ListenAndServe() }()
		select {
		case err := <-done:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return server.Shutdown(shutdown)
		}
	case "gc":
		blobs, err := blobStore(cfg)
		if err != nil {
			return err
		}
		n, err := (&device.Service{DB: database, Objects: blobs, Logger: slog.Default(),
			AttachmentGC: replicator.New(database, blobs, journal.New(database)).GCSweep,
		}).GCSweep(ctx)
		fmt.Fprintf(os.Stdout, "deleted %d unreferenced blobs\n", n)
		return err
	case "import-gateway":
		fs := flag.NewFlagSet("import-gateway", flag.ContinueOnError)
		adminURL := fs.String("gateway-admin-url", "", "Sync Gateway admin URL")
		username := fs.String("username", "", "Sync Gateway admin username")
		password := fs.String("password", "", "Sync Gateway admin password")
		sgDatabase := fs.String("database", "floox", "Sync Gateway database")
		if err = fs.Parse(args[1:]); err != nil {
			return err
		}
		blobs, err := blobStore(cfg)
		if err != nil {
			return err
		}
		peer := replicator.New(database, blobs, journal.New(database))
		n, err := peer.Import(ctx, replicator.Gateway{AdminURL: *adminURL, Username: *username, Password: *password, Database: *sgDatabase})
		fmt.Fprintf(os.Stdout, "imported %d revisions\n", n)
		return err
	case "user":
		if len(args) < 2 {
			return errors.New("usage: floox user add|set-password|pairing-code|list")
		}
		options := flag.NewFlagSet("user "+args[1], flag.ContinueOnError)
		email := options.String("email", "", "Email address")
		name := options.String("name", "", "Display name")
		admin := options.Bool("admin", false, "Administrator")
		stdin := options.Bool("password-stdin", false, "Read password from stdin")
		if err = options.Parse(args[2:]); err != nil {
			return err
		}
		if options.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		var dex *auth.Dex
		if cfg.DexMode() {
			dex, err = auth.NewDex(cfg.DexGRPCAddr)
			if err != nil {
				return err
			}
			defer dex.Close()
		}
		switch args[1] {
		case "add":
			if dex != nil && !*stdin {
				return errors.New("dex mode requires --password-stdin")
			}
			if dex == nil && *stdin {
				return errors.New("passwords are managed by the external identity provider")
			}
			var password string
			if *stdin {
				password, err = readPassword()
				if err != nil {
					return err
				}
				if err = auth.ValidatePassword(password); err != nil {
					return err
				}
			}
			user, err := auth.AddUser(ctx, database, *email, *name, *admin)
			if err != nil {
				return err
			}
			if dex != nil {
				if err = dex.CreatePassword(ctx, user, password); err != nil {
					_, rollback := database.NewDelete().Model(user).WherePK().Exec(ctx)
					return errors.Join(err, rollback)
				}
			}
			fmt.Fprintln(os.Stdout, user.Email)
			return nil
		case "set-password":
			if dex == nil {
				return errors.New("passwords are managed by the external identity provider")
			}
			if !*stdin {
				return errors.New("--password-stdin is required")
			}
			user := new(auth.User)
			if err = database.NewSelect().Model(user).Where("email = ?", strings.ToLower(*email)).Scan(ctx); err != nil {
				return err
			}
			password, err := readPassword()
			if err != nil {
				return err
			}
			err = dex.UpdatePassword(ctx, user.Email, user.Name, password)
			if errors.Is(err, auth.ErrPasswordAccountNotFound) {
				err = dex.CreatePassword(ctx, user, password)
			}
			if err != nil {
				return err
			}
			_, err = database.NewDelete().Model((*web.Session)(nil)).Where("user_id = ?", user.ID).Exec(ctx)
			return err
		case "pairing-code":
			user := new(auth.User)
			if err = database.NewSelect().Model(user).Where("email = ?", strings.ToLower(*email)).Scan(ctx); err != nil {
				return err
			}
			code, err := (&device.Service{DB: database}).IssueCode(ctx, user.ID)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stdout, "server=%s\ncode=%s\n", cfg.PublicURL, code)
			return nil
		case "list":
			var users []auth.User
			if err = database.NewSelect().Model(&users).Order("email ASC").Scan(ctx); err != nil {
				return err
			}
			for _, user := range users {
				fmt.Fprintf(os.Stdout, "%s\t%s\tadmin=%t\n", user.Email, user.Name, user.IsAdmin)
			}
			return nil
		default:
			return errors.New("usage: floox user add|set-password|pairing-code|list")
		}
	case "demo":
		blobs, err := blobStore(cfg)
		if err != nil {
			return err
		}
		return demo.Run(ctx, cfg, database, blobs, args[1:], os.Stdout)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// blobStore returns the configured content store: an S3-compatible bucket
// when FLOOX_S3_ENDPOINT is set, local disk under the data dir otherwise.
func blobStore(cfg config.Config) (blob.Store, error) {
	if cfg.S3Endpoint == "" {
		return blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")), nil
	}
	endpoint, secure := strings.CutPrefix(cfg.S3Endpoint, "https://")
	if strings.HasPrefix(cfg.S3Endpoint, "http://") {
		endpoint = strings.TrimPrefix(cfg.S3Endpoint, "http://")
		secure = false
	} else if !secure {
		endpoint = cfg.S3Endpoint
		secure = true
	}
	return blob.NewS3(blob.S3Config{
		Endpoint: endpoint, Secure: secure,
		AccessKeyID: cfg.S3AccessKey, SecretAccessKey: cfg.S3SecretKey,
		Region: cfg.S3Region, Bucket: cfg.S3Bucket, BucketLookupDNS: cfg.S3BucketLookupDNS,
		Prefix: cfg.S3Prefix,
	})
}

func readPassword() (string, error) {
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, 74)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), nil
}
func healthcheck() error {
	listen := os.Getenv("FLOOX_LISTEN")
	if listen == "" {
		listen = ":8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("healthz: HTTP %d", response.StatusCode)
	}
	return nil
}
