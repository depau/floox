package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/depau/floox/internal/ai"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/extras"
	"github.com/depau/floox/internal/gateway"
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
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("floox", "error", err)
		os.Exit(1)
	}
}
func run(args []string) error {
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
		if err = auth.Bootstrap(ctx, database, cfg.BootstrapAdminEmail); err != nil {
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
		var journalLoop *journal.Journal
		var deviceService *device.Service
		replicatorOn := os.Getenv("FLOOX_REPLICATOR") == "1" // until the milestone 11 cutover
		if cfg.GatewayAdminURL != "" || replicatorOn {
			client := gateway.New(gateway.Config{
				AdminURL: cfg.GatewayAdminURL, Username: cfg.GatewayUsername, Password: cfg.GatewayPassword, Database: cfg.GatewayDatabase,
			})
			deviceService = &device.Service{
				ClusterConfig: device.ClusterConfig{PublicURL: cfg.PublicURL},
				DB:            database,
				Objects:       blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")),
				Gateway: &gateway.Config{
					AdminURL: cfg.GatewayAdminURL, Username: cfg.GatewayUsername,
					Password: cfg.GatewayPassword, Database: cfg.GatewayDatabase,
				},
				GatewayPublicURL: cfg.GatewayPublicURL,
				Logger:           slog.Default(),
			}
			deviceService.Register(webServer)
			journalLoop = journal.New(database, client)
			if replicatorOn {
				peer := replicator.New(database, blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")), journalLoop)
				deviceService.Replicator = peer.Serve
				journalLoop.UseRevisions(peer)
			}
		}
		noteService := notes.Register(webServer, journalLoop, deviceService, blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")), cfg.DataDir)
		defer noteService.Close()
		bookService := books.Register(webServer, journalLoop, deviceService)
		mcp.Register(webServer, bookService, noteService)
		stats.Register(webServer, deviceService)
		defer store.Register(webServer, bookService, journalLoop, deviceService, sealer).Close()
		extras.Register(webServer, deviceService, blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")), sealer, journalLoop)
		ai.Register(webServer, deviceService)
		if journalLoop != nil && !replicatorOn {
			go func() {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						if _, err := journalLoop.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
							slog.Error("journal run failed", "error", err)
						}
					}
				}
			}()
		}
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// OSS bucket operations use the same root path as the browser UI.
			if deviceService != nil && strings.HasPrefix(r.Header.Get("Authorization"), "OSS ") {
				deviceService.ServeHTTP(w, r)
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
	case "import-gateway":
		fs := flag.NewFlagSet("import-gateway", flag.ContinueOnError)
		adminURL := fs.String("gateway-admin-url", "", "Sync Gateway admin URL")
		username := fs.String("username", "", "Sync Gateway admin username")
		password := fs.String("password", "", "Sync Gateway admin password")
		sgDatabase := fs.String("database", cfg.GatewayDatabase, "Sync Gateway database")
		if err = fs.Parse(args[1:]); err != nil {
			return err
		}
		peer := replicator.New(database, blob.NewLocal(filepath.Join(cfg.DataDir, "blobs")), journal.New(database, nil))
		n, err := peer.Import(ctx, gateway.Config{AdminURL: *adminURL, Username: *username, Password: *password, Database: *sgDatabase})
		fmt.Fprintf(os.Stdout, "imported %d revisions\n", n)
		return err
	case "gateway-setup":
		fs := flag.NewFlagSet("gateway-setup", flag.ContinueOnError)
		clusterOnly := fs.Bool("cluster-only", false, "initialize the Couchbase cluster only, before starting Sync Gateway")
		couchbaseURL := fs.String("couchbase-url", os.Getenv("FLOOX_COUCHBASE_URL"), "Couchbase cluster URL")
		couchbaseUsername := fs.String("couchbase-username", os.Getenv("FLOOX_COUCHBASE_USERNAME"), "Couchbase cluster username")
		couchbasePassword := fs.String("couchbase-password", os.Getenv("FLOOX_COUCHBASE_PASSWORD"), "Couchbase cluster password")
		if err = fs.Parse(args[1:]); err != nil {
			return err
		}
		gatewayConfig := gateway.Config{
			AdminURL: cfg.GatewayAdminURL, Username: cfg.GatewayUsername,
			Password: cfg.GatewayPassword, Database: cfg.GatewayDatabase,
			CouchbaseURL: *couchbaseURL, CouchbaseUsername: *couchbaseUsername, CouchbasePassword: *couchbasePassword,
		}
		if gatewayConfig.AdminURL == "" || gatewayConfig.CouchbaseURL == "" {
			return errors.New("gateway-setup: FLOOX_GATEWAY_ADMIN_URL and a Couchbase URL are required")
		}
		if *clusterOnly {
			return gateway.SetupCouchbase(ctx, gatewayConfig)
		}
		return gateway.Setup(ctx, gatewayConfig)
	case "user":
		if len(args) < 2 {
			return errors.New("usage: floox user add|set-password|list")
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
			return errors.New("usage: floox user add|set-password|list")
		}
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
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
