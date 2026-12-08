package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	dockerclient "github.com/docker/docker/client"

	"github.com/sebastianfs82/mcpwatcher/internal/config"
	"github.com/sebastianfs82/mcpwatcher/internal/metamcp"
	"github.com/sebastianfs82/mcpwatcher/internal/provider"
	"github.com/sebastianfs82/mcpwatcher/internal/reconciler"
	"github.com/sebastianfs82/mcpwatcher/internal/spec"
	"github.com/sebastianfs82/mcpwatcher/internal/watcher"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		logger.Warn("unknown LOG_LEVEL, using info", "value", cfg.LogLevel)
		level = slog.LevelInfo
	}
	logger = slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	api := metamcp.New(cfg.MetaMCPURL, cfg.MetaMCPEmail, cfg.MetaMCPPassword)

	providers := map[string]watcher.Provider{}
	watch := map[string]bool{}
	var docker *dockerclient.Client
	if cfg.DockerEnabled {
		// DOCKER_HOST selects a socket proxy; the default is the Unix socket.
		docker, err = dockerclient.NewClientWithOpts(dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation())
		if err != nil {
			logger.Error("failed to create Docker client", "error", err)
			os.Exit(1)
		}
		defer func() { _ = docker.Close() }()
		providers[spec.SourceDocker] = provider.NewDocker(docker, provider.DockerOptions{
			Prefix:            cfg.LabelPrefix,
			DefaultPort:       cfg.DefaultPort,
			DefaultPath:       cfg.DefaultPath,
			DefaultNamespaces: cfg.DefaultNamespaces,
		}, logger.With("provider", "docker"))
		watch[spec.SourceDocker] = true
	}
	if cfg.ConfigPath != "" {
		providers[spec.SourceFile] = provider.NewFile(cfg.ConfigPath, cfg.DefaultNamespaces, cfg.PollInterval, logger.With("provider", "file"))
		watch[spec.SourceFile] = cfg.WatchConfig
	}

	rec := reconciler.New(api, reconciler.Options{
		AdoptExisting:    cfg.AdoptExisting,
		DeleteOnStop:     cfg.DeleteOnStop,
		CreateNamespaces: cfg.CreateNamespaces,
		DryRun:           cfg.DryRun,
	}, logger)
	w := watcher.New(providers, watch, rec, cfg.ReconcileInterval, cfg.Debounce, logger)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", healthHandler(docker, api, w))
	srv := &http.Server{Addr: cfg.HealthAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("health server error", "error", err)
		}
	}()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	logger.Info("mcpwatcher started",
		"version", version,
		"metamcp", cfg.MetaMCPURL,
		"docker", cfg.DockerEnabled,
		"config_path", cfg.ConfigPath,
		"label_prefix", cfg.LabelPrefix,
		"default_namespaces", cfg.DefaultNamespaces,
		"adopt_existing", cfg.AdoptExisting,
		"delete_on_stop", cfg.DeleteOnStop,
		"dry_run", cfg.DryRun,
	)
	w.Run(ctx)
	logger.Info("mcpwatcher shutting down")
}

// healthHandler reports 200 when Docker (if used) and MetaMCP answer and the
// last reconciliation could read MetaMCP. Problems with single definitions
// are listed but do not make the check fail.
func healthHandler(docker *dockerclient.Client, api *metamcp.Client, w *watcher.Watcher) http.HandlerFunc {
	type result struct {
		Docker  string         `json:"docker,omitempty"`
		MetaMCP string         `json:"metamcp"`
		Status  watcher.Status `json:"reconcile"`
	}
	return func(rw http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()

		res := result{MetaMCP: "ok", Status: w.Status()}
		healthy := true
		if docker != nil {
			res.Docker = "ok"
			if _, err := docker.Ping(ctx); err != nil {
				res.Docker = err.Error()
				healthy = false
			}
		}
		if err := api.Ping(ctx); err != nil {
			res.MetaMCP = err.Error()
			healthy = false
		}
		if res.Status.LastError != "" {
			healthy = false
		}

		rw.Header().Set("Content-Type", "application/json")
		if healthy {
			rw.WriteHeader(http.StatusOK)
		} else {
			rw.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(rw).Encode(res)
	}
}
