// Command komposer manages a root docker compose stack and the independent
// stacks that join it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/DragonSecurity/komposer/internal/api"
	"github.com/DragonSecurity/komposer/internal/backup"
	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/console"
	"github.com/DragonSecurity/komposer/internal/firewall"
	"github.com/DragonSecurity/komposer/internal/stacks"
	"github.com/DragonSecurity/komposer/internal/store"
	"github.com/DragonSecurity/komposer/web"
)

func main() {
	sub := ""
	if len(os.Args) > 1 {
		sub = os.Args[1]
	}
	var err error
	switch sub {
	case "openapi":
		err = dumpOpenAPI()
	case "install":
		err = install(os.Args[2:])
	case "uninstall":
		err = uninstall(os.Args[2:])
	case "restore":
		err = restoreCmd(os.Args[2:])
	default:
		if err = run(os.Args[1:]); err != nil {
			slog.Error("komposer stopped", "err", err)
			os.Exit(1)
		}
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "komposer:", err)
		os.Exit(1)
	}
}

// serverFlags are the server's settings. `install` takes the same flags and
// writes them into the systemd unit, so the two cannot drift apart.
type serverFlags struct {
	listen, dataDir, network, docker, nft, backups string
}

func (f *serverFlags) register(fs *flag.FlagSet, dataDefault string) {
	fs.StringVar(&f.listen, "listen", env("KOMPOSER_LISTEN", "127.0.0.1:8080"), "address to listen on")
	fs.StringVar(&f.dataDir, "data", env("KOMPOSER_DATA", dataDefault), "data directory (database, stacks, token)")
	fs.StringVar(&f.network, "network", env("KOMPOSER_NETWORK", "komposer"), "shared docker network exposed services join")
	fs.StringVar(&f.docker, "docker", env("KOMPOSER_DOCKER", "docker"), "docker binary")
	fs.StringVar(&f.nft, "nft", env("KOMPOSER_NFT", "nft"), `nft command, e.g. "sudo -n nft" when not running as root`)
	fs.StringVar(&f.backups, "backups", env("KOMPOSER_BACKUPS", "/backups"), "where backups are exported to on this host")
}

// args renders the flags back into a command line.
func (f *serverFlags) args() []string {
	return []string{"-listen", f.listen, "-data", f.dataDir, "-network", f.network, "-docker", f.docker, "-nft", f.nft, "-backups", f.backups}
}

// dumpOpenAPI prints the OpenAPI document without starting the server; the
// UI's TypeScript types are generated from it.
func dumpOpenAPI() error {
	humaAPI := humago.New(http.NewServeMux(), api.Config())
	api.Register(humaAPI, nil, nil)
	api.RegisterFiles(humaAPI, nil)
	api.RegisterFirewall(humaAPI, nil)
	api.RegisterBackups(humaAPI, nil)
	api.RegisterConsole(humaAPI, nil)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(humaAPI.OpenAPI())
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func run(argv []string) error {
	var cfg serverFlags
	fs := flag.NewFlagSet("komposer", flag.ExitOnError)
	cfg.register(fs, "./data")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: komposer [flags]          run the server\n       komposer install [flags]  install as a systemd service (run as root)\n       komposer uninstall        remove the systemd service\n       komposer restore -check   check that a backup could rebuild this host\n       komposer openapi          print the OpenAPI document\n\nFlags:\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(argv)
	listen, dataDir, network, dockerBin, nftCmd := &cfg.listen, &cfg.dataDir, &cfg.network, &cfg.docker, &cfg.nft

	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		return err
	}
	abs, err := filepath.Abs(*dataDir)
	if err != nil {
		return err
	}

	token := os.Getenv("KOMPOSER_TOKEN")
	if token == "" {
		tokenPath := filepath.Join(abs, "token")
		var created bool
		token, created, err = api.LoadOrCreateToken(tokenPath)
		if err != nil {
			return fmt.Errorf("api token: %w", err)
		}
		if created {
			slog.Info("generated API token", "file", tokenPath)
		}
	} else if len(token) < 16 {
		return errors.New("KOMPOSER_TOKEN must be at least 16 characters")
	}

	db, err := store.Open(filepath.Join(abs, "komposer.db"))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := &compose.Runner{Docker: *dockerBin}
	// Operations get their own context so a shutdown signal does not kill a
	// half-finished `compose up`; they are waited for below instead.
	opsCtx, cancelOps := context.WithCancel(context.Background())
	defer cancelOps()
	svc, err := stacks.New(opsCtx, stacks.Config{DB: db, Runner: runner, DataDir: abs, Network: *network})
	if err != nil {
		return err
	}

	fw, err := firewall.New(db, &firewall.Exec{Command: strings.Fields(*nftCmd)}, firewall.ListenGuard(*listen, firewall.HostIfaceOf))
	if err != nil {
		return err
	}
	// Reload the confirmed rules (nftables does not survive a reboot) and roll
	// back any trial left pending by a crash. A host without nftables is not
	// an error: the firewall page explains why it is unavailable.
	if err := fw.Recover(ctx); err != nil {
		if errors.Is(err, firewall.ErrUnavailable) {
			slog.Info("firewall management unavailable", "reason", err)
		} else {
			slog.Error("firewall recovery failed", "err", err)
		}
	}

	backupDir, err := filepath.Abs(cfg.backups)
	if err != nil {
		return err
	}
	// Unlike operations, a backup stops at once on shutdown: it can run long,
	// and the next one starts over anyway.
	bk, err := backup.New(ctx, backup.Config{
		DB: db, Source: svc, Docker: *dockerBin, DataDir: abs, Dir: backupDir, Version: api.Version,
		Server: backup.ServerSettings{Listen: *listen, Data: abs, Network: *network},
	})
	if err != nil {
		return err
	}
	go bk.Schedule(ctx)

	mux := http.NewServeMux()
	humaAPI := humago.New(mux, api.Config())
	api.Register(humaAPI, svc, runner)
	api.RegisterFiles(humaAPI, svc)
	api.RegisterFirewall(humaAPI, fw)
	api.RegisterBackups(humaAPI, bk)
	consoles := console.New(console.Config{Docker: runner, Containers: svc.Containers})
	api.RegisterConsole(humaAPI, consoles)
	mux.Handle("GET "+api.ConsolePath, api.ConsoleHandler(consoles))
	mux.Handle("/", web.Handler())

	srv := &http.Server{
		Addr:              *listen,
		Handler:           api.WithClientAddr(api.RequireToken(token, mux)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		slog.Info("komposer listening", "addr", "http://"+*listen, "data", abs, "network", *network)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	stop() // a second Ctrl-C now exits immediately
	slog.Info("shutting down; waiting for running operations (Ctrl-C again to force)")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	// Shutdown does not track WebSocket connections: close the consoles,
	// ending what each started, so none is left running in a container.
	if err := consoles.CloseAll(shutdownCtx); err != nil {
		slog.Warn("consoles did not all close in time", "err", err)
	}
	// A trial can no longer be confirmed once the API is gone: undo it now
	// rather than leave unconfirmed rules live until the next start.
	if rec, err := fw.Rollback(shutdownCtx, ""); err == nil {
		slog.Info("rolled back unconfirmed firewall apply", "apply", rec.ID)
	}
	bk.Wait()
	svc.Wait()
	return nil
}
