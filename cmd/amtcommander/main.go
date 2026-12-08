package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/anandr90/amtcommander-public/internal/device"
	"github.com/anandr90/amtcommander-public/internal/fleet"
	"github.com/anandr90/amtcommander-public/internal/gateway"
	"github.com/anandr90/amtcommander-public/internal/observability"
	"github.com/anandr90/amtcommander-public/internal/session"
	"github.com/anandr90/amtcommander-public/internal/simulator"
)

func run(ctx context.Context) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(s.webDir, "index.html")); err != nil {
		return fmt.Errorf("open built UI (run npm ci and npm run build in web first): %w", err)
	}
	legacy := s.transport == "legacy"
	dial := s.networks.DialContext
	if legacy {
		dial = s.networks.DialLegacyContext
	}
	var driver amt.Driver = simulator.New()
	if !s.access.Simulated {
		t := device.Transport(s.tls, dial)
		defer t.CloseIdleConnections()
		driver = device.Driver{Transport: t, Legacy: legacy}
	}
	f, err := fleet.Open(fleet.Options{DBPath: filepath.Join(s.stateDir, "fleet.sqlite"), Key: s.key, KeyID: s.activeKey, Keys: s.keys, TrustRevision: s.trustRevision, Driver: driver, Actor: gateway.Actor})
	if err != nil {
		return err
	}
	defer f.Close()
	b := session.New(session.Options{Resolve: f.Resolve, Actor: gateway.Actor, Origin: s.access.Origin, Simulated: s.access.Simulated, Legacy: legacy, TLSConfig: s.tls, DialContext: dial})
	defer b.Close()
	app := http.NewServeMux()
	f.Register(app, b.EndMachineSessions)
	f.RegisterTelemetry(app, s.telemetry)
	b.Register(app)
	app.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"simulated": s.access.Simulated, "transport": s.transport, "grafanaUrl": s.grafana})
	})
	app.HandleFunc("/api/", http.NotFound)
	static := http.FileServerFS(os.DirFS(s.webDir))
	app.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Revalidate the entry document across releases. Vite fingerprints the assets it references.
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		static.ServeHTTP(w, r)
	})
	public := http.NewServeMux()
	public.Handle("/", s.access.WithIdentity(app))
	public.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	metrics := http.NewServeMux()
	metrics.Handle("GET /metrics", observability.Handler(f.Snapshot))
	webServer := &http.Server{Addr: s.listen, Handler: http.MaxBytesHandler(public, 2<<20), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	metricsServer := &http.Server{Addr: s.metrics, Handler: metrics, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	done := make(chan error, 2)
	for _, server := range []*http.Server{webServer, metricsServer} {
		go func(srv *http.Server) { done <- srv.ListenAndServe() }(server)
	}
	log.Printf("AMTCommander at %s (simulator=%t)", s.access.Origin, s.access.Simulated)
	select {
	case <-ctx.Done():
	case err = <-done:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = webServer.Shutdown(shutdown)
	_ = metricsServer.Shutdown(shutdown)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}
