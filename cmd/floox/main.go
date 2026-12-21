package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/db"
	"github.com/depau/floox/internal/web"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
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
		handler, err := web.New(ctx, cfg, database, sealer)
		if err != nil {
			return err
		}
		defer handler.Close()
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
