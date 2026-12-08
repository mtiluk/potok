package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	nethttp "net/http"

	"github.com/mtiluk/potok/internal/server/blobstore"
	"github.com/mtiluk/potok/internal/server/config"
	httpapi "github.com/mtiluk/potok/internal/server/http"
	"github.com/mtiluk/potok/internal/server/store"
)

// shutdownTimeout is how long in-flight requests (an upload, say) get to
// finish after a stop signal before the server closes anyway.
const shutdownTimeout = 30 * time.Second

func main() {
	// `potokd healthcheck` asks the running server whether it is healthy.
	// Container images without curl use it for their HEALTHCHECK.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}

	slog.Info("Starting Potok server...")
	cfg, err := config.LoadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "LoadConfig() error: %v\n", err)
		os.Exit(1)
	}
	slog.Info("Config loaded successfully", "addr", cfg.Addr, "dataDir", cfg.DataDir, "databaseURL", cfg.DatabaseURL, "allowRegistration", cfg.AllowRegistration)

	conn, err := store.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Open() error: %v\n", err)
		os.Exit(1)
	}
	defer conn.Close()
	slog.Info("Database connection established")

	slog.Info("Running database migrations")
	if err := conn.Migrate(); err != nil {
		fmt.Fprintf(os.Stderr, "Migrate() error: %v\n", err)
		os.Exit(1)
	}
	slog.Info("Database migrations completed successfully")

	slog.Info("Starting HTTP server")
	handler := httpapi.NewHandler(conn, *blobstore.New(cfg.DataDir))
	handler.SetOpenRegistration(cfg.AllowRegistration)
	nethttp.HandleFunc("GET /health", handler.Health)
	nethttp.HandleFunc("POST /register", handler.Register)
	nethttp.Handle("POST /vaults", handler.APIKeyAuth(nethttp.HandlerFunc(handler.CreateVault)))
	nethttp.Handle("GET /vaults", handler.APIKeyAuth(nethttp.HandlerFunc(handler.ListVaults)))
	nethttp.Handle("GET /vaults/{name}", handler.APIKeyAuth(nethttp.HandlerFunc(handler.VaultByName)))
	nethttp.Handle("DELETE /vaults/{name}", handler.APIKeyAuth(nethttp.HandlerFunc(handler.DeleteVault)))
	nethttp.Handle("PUT /vaults/{name}/blobs/{id}", handler.APIKeyAuth(nethttp.HandlerFunc(handler.PutBlob)))
	nethttp.Handle("GET /vaults/{name}/blobs/{id}", handler.APIKeyAuth(nethttp.HandlerFunc(handler.GetBlob)))
	nethttp.Handle("POST /vaults/{name}/prune", handler.APIKeyAuth(nethttp.HandlerFunc(handler.PruneBlobs)))
	nethttp.Handle("PUT /vaults/{name}/manifest", handler.APIKeyAuth(nethttp.HandlerFunc(handler.PutManifest)))
	nethttp.Handle("GET /vaults/{name}/manifest", handler.APIKeyAuth(nethttp.HandlerFunc(handler.GetManifest)))
	nethttp.Handle("PUT /vaults/{name}/kdf", handler.APIKeyAuth(nethttp.HandlerFunc(handler.RekeyVault)))
	nethttp.Handle("GET /me", handler.APIKeyAuth(nethttp.HandlerFunc(handler.Me)))

	// Stop cleanly on Ctrl+C or SIGTERM (docker stop, systemd): finish
	// in-flight requests, then close the database.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := httpapi.NewServer(cfg.Addr, nethttp.DefaultServeMux)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("Listening", "addr", cfg.Addr)

	select {
	case err := <-serveErr:
		slog.Error("HTTP server failed", "err", err)
		conn.Close()
		os.Exit(1)
	case <-ctx.Done():
	}

	slog.Info("Shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("Shutdown did not finish cleanly", "err", err)
	}
	if err := <-serveErr; err != nil && !errors.Is(err, nethttp.ErrServerClosed) {
		slog.Error("HTTP server failed", "err", err)
	}
	slog.Info("Stopped")
}

// healthcheck requests /health from the server at $ADDR and returns the exit
// code: 0 if it answered 200 OK, 1 otherwise.
func healthcheck() int {
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck: bad ADDR", addr+":", err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := nethttp.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != nethttp.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck:", resp.Status)
		return 1
	}
	return 0
}
