package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	apiembed "github.com/muriloscolari/attendancemanager/api"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	"github.com/muriloscolari/attendancemanager/api/internal/database"
	"github.com/muriloscolari/attendancemanager/api/internal/handlers"
	"github.com/muriloscolari/attendancemanager/api/internal/mediaclient"
	"github.com/muriloscolari/attendancemanager/api/internal/payment"
	"github.com/muriloscolari/attendancemanager/api/internal/repository"
	"github.com/muriloscolari/attendancemanager/api/internal/storage"
	"github.com/muriloscolari/attendancemanager/api/internal/telemetry"
	"github.com/muriloscolari/attendancemanager/api/internal/web"
)

func main() {
	ringHandler := telemetry.NewRingHandler(
		slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}),
		200,
	)
	logger := slog.New(ringHandler)
	slog.SetDefault(logger)

	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		logger.Error("configuração inválida", "err", err)
		os.Exit(1)
	}

	brLoc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		brLoc = time.FixedZone("BRT", -3*3600)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("falha ao conectar no PostgreSQL", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := database.Migrate(ctx, pool); err != nil {
		logger.Error("falha ao executar migrations", "err", err)
		os.Exit(1)
	}

	stor, err := storage.New(ctx, cfg)
	if err != nil {
		logger.Error("falha ao inicializar storage", "err", err)
		os.Exit(1)
	}

	renderer, err := web.NewRendererFromFS(apiembed.WebFS, cfg, brLoc)
	if err != nil {
		logger.Error("falha ao inicializar templates", "err", err)
		os.Exit(1)
	}

	repo := repository.New(pool)
	collector := telemetry.NewCollector(repo, cfg.SecretKey, brLoc)
	srvHandler, err := handlers.NewServer(
		cfg,
		repo,
		stor,
		mediaclient.New(cfg.MediaServiceURL, cfg.MediaInternalToken),
		payment.NewAbacateClient(cfg.AbacateAPIKey),
		payment.NewMercadoPagoClient(cfg),
		renderer,
		apiembed.WebFS,
		brLoc,
	)
	if err != nil {
		logger.Error("falha ao montar servidor", "err", err)
		os.Exit(1)
	}
	srvHandler.Telemetry = collector
	srvHandler.LogRing = ringHandler

	telemetryCtx, telemetryCancel := context.WithCancel(context.Background())
	defer telemetryCancel()
	go collector.Run(telemetryCtx)

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srvHandler.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("API Go iniciada", "port", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("erro no servidor HTTP", "err", err)
			os.Exit(1)
		}
	}()

	var adminServer *http.Server
	if cfg.IsAdminEnabled() {
		adminServer = &http.Server{
			Addr:              ":" + cfg.AdminPort,
			Handler:           srvHandler.AdminRouter(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			logger.Info("Painel Admin (Tailscale) iniciado", "port", cfg.AdminPort)
			if err := adminServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("erro no servidor Admin", "err", err)
			}
		}()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	logger.Info("encerrando servidor...")
	telemetryCancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutCancel()
	if err := httpServer.Shutdown(shutCtx); err != nil {
		logger.Error("erro no shutdown", "err", err)
	}
	if adminServer != nil {
		if err := adminServer.Shutdown(shutCtx); err != nil {
			logger.Error("erro no shutdown do admin", "err", err)
		}
	}
}
