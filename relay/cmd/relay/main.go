package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/bridge"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
)

func main() {
	cfg, err := config.ParseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		slog.Error("invalid configuration", "err", err)
		os.Exit(2)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	h := bridge.NewHandler(cfg, net.DefaultResolver)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		slog.Info("shutting down relay server")
		h.CloseAll()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	slog.Info("starting Roblox WebTransport HTTPS relay",
		"listen", cfg.ListenAddr,
		"authRequired", cfg.AuthToken != "",
		"allowedHosts", cfg.AllowedHostSuffixes,
		"maxSessions", cfg.MaxSessions,
	)

	var serveErr error
	if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
		serveErr = srv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
	} else {
		serveErr = srv.ListenAndServe()
	}

	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		slog.Error("server exited with error", "err", serveErr)
		os.Exit(1)
	}
}
