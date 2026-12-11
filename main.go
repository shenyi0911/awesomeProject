package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/app"
	"algorithm-platform/internal/config"
	"algorithm-platform/internal/domain/serviceimpl"
	"algorithm-platform/internal/filestorage"
	"algorithm-platform/internal/handler"
	platformmetrics "algorithm-platform/internal/metrics"
	"algorithm-platform/internal/repository/dao"
	"algorithm-platform/internal/repository/gormrepo"
	"algorithm-platform/internal/router"
	"algorithm-platform/internal/runtime"
	"algorithm-platform/internal/syncsource"
	"algorithm-platform/pkg/logger"
)

func main() {
	cfgPath := os.Getenv("CONFIG_PATH")
	if cfgPath == "" {
		cfgPath = "config.yaml"
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("load config failed", "error", err)
		os.Exit(1)
	}

	setupLogger(cfg.Log.Level)
	gin.SetMode(cfg.Server.Mode)

	// Startup dependency initialization (database connection, schema, bucket) shares a single timeout.
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelStartup()

	db, err := dao.OpenGORMDB(startupCtx, cfg.Repository.SQL.Driver, cfg.Repository.SQL.DSN,
		cfg.Repository.SQL.AutoMigrate != nil && *cfg.Repository.SQL.AutoMigrate)
	if err != nil {
		logger.Error("open sql repository failed", "error", err)
		os.Exit(1)
	}
	sqlDB, err := db.DB()
	if err != nil {
		logger.Error("get underlying sql db failed", "error", err)
		os.Exit(1)
	}
	sqlDB.SetMaxOpenConns(cfg.Repository.SQL.MaxOpenConns)
	sqlDB.SetMaxIdleConns(cfg.Repository.SQL.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(cfg.Repository.SQL.ConnMaxLifetime.D())
	sqlDB.SetConnMaxIdleTime(cfg.Repository.SQL.ConnMaxIdleTime.D())

	algoRepo := gormrepo.NewGORMAlgorithmRepository(db)
	verRepo := gormrepo.NewGORMVersionRepository(db)
	infoRepo := gormrepo.NewInfoRepository(algoRepo, verRepo)
	sessRepo := gormrepo.NewGORMSessionRepository(db)
	syncRepo := gormrepo.NewGORMSyncRepository(db)

	fileStorage, err := filestorage.NewS3FileStorage(
		cfg.FileStorage.S3.Endpoint,
		cfg.FileStorage.S3.AccessKey,
		cfg.FileStorage.S3.SecretKey,
		cfg.FileStorage.S3.Bucket,
		cfg.FileStorage.S3.UseSSL,
	)
	if err != nil {
		logger.Error("init s3 file storage failed", "error", err)
		os.Exit(1)
	}

	infoSvc := serviceimpl.NewInfoService(infoRepo)

	// Session service: sessions are persisted in PostgreSQL and expired ones are purged periodically.
	sessSvc := serviceimpl.NewSessionService(sessRepo, cfg.Session.TTL.D(), cfg.Session.MaxPerAlgorithm,
		cfg.Session.TouchInterval.D())

	lifeCtx, stopLife := context.WithCancel(context.Background())
	sessSvc.StartGC(lifeCtx, cfg.Session.GCInterval.D())

	// Runtime orchestrator: launches published algorithms on startup and starts/stops processes on publish/archive.
	registry := platformmetrics.New()
	rtMgr := runtime.New(runtime.Options{
		Workspace:           cfg.Runtime.Workspace,
		DaprBin:             cfg.Runtime.DaprBin,
		ReleaseCheckEnabled: cfg.Runtime.ReleaseCheck,
		ReleaseCacheTTL:     cfg.Runtime.ReleaseCacheTTL.D(),
		InvokeTimeout:       cfg.Runtime.InvokeTimeout.D(),
		MaxResponseBytes:    cfg.Runtime.MaxResponseBytes,
		MaxRestarts:         cfg.Runtime.MaxRestarts,
		Resolver:            verRepo,
		Downloader:          fileStorage,
		PortResolver:        algoRepo,
	})
	// Version service owns publish/archive end to end, including process launch and reclamation.
	// algoSvc depends on verSvc to cascade version cleanup when an algorithm is deleted.
	verSvc := serviceimpl.NewVersionService(algoRepo, verRepo, fileStorage, rtMgr)
	algoSvc := serviceimpl.NewAlgorithmService(algoRepo, verSvc, sessSvc, fileStorage, rtMgr)
	rtMgr.Start(lifeCtx)

	// Application layer: orchestration for invoke -> session -> forward.
	invokeApp := app.NewInvokeApp(rtMgr, algoSvc, sessSvc, cfg.Session.StatefulCacheTTL.D(), cfg.Session.LockWait.D(), registry)
	// Algorithm updates/deletes must drop cached invocation metadata immediately.
	algoSvc.SetMetaInvalidator(invokeApp.InvalidateMeta)

	// Deployment shape: same binary, different sync endpoint and client.
	var syncExportHandler *handler.SyncExportHandler
	var syncPullHandler *handler.SyncPullHandler
	switch cfg.Deploy.Mode {
	case "offline":
		if cfg.Sync.Token == "" {
			logger.Warn("sync.token is empty; the offline node will call the central API without authentication")
		}
		source := syncsource.NewHTTPSource(cfg.Sync.CentralURL, cfg.Sync.Token, cfg.Sync.Timeout.D())
		pullApp := app.NewSyncApp(app.SyncOptions{
			AlgoRepo:    algoRepo,
			VerRepo:     verRepo,
			SyncRepo:    syncRepo,
			Storage:     fileStorage,
			Sessions:    sessRepo,
			Launcher:    rtMgr,
			Source:      source,
			Timeout:     cfg.Sync.Timeout.D(),
			Concurrency: cfg.Sync.Concurrency,
		})
		syncPullHandler = handler.NewSyncPullHandler(pullApp)
	default: // central
		exportApp := app.NewSyncApp(app.SyncOptions{
			AlgoRepo: algoRepo,
			VerRepo:  verRepo,
			SyncRepo: syncRepo,
			Storage:  fileStorage,
			Timeout:  cfg.Sync.Timeout.D(),
		})
		syncExportHandler = handler.NewSyncExportHandler(exportApp)
	}

	deps := &router.Dependencies{
		AlgorithmHandler:  handler.NewAlgorithmHandler(algoSvc),
		VersionHandler:    handler.NewVersionHandler(verSvc, cfg.Server.MaxFileBytes),
		InfoHandler:       handler.NewInfoHandler(infoSvc),
		CalculateHandler:  handler.NewCalculateHandler(invokeApp),
		SyncExportHandler: syncExportHandler,
		SyncPullHandler:   syncPullHandler,
		DeployMode:        cfg.Deploy.Mode,
		Readiness: func(ctx context.Context) error {
			if err := sqlDB.PingContext(ctx); err != nil {
				return fmt.Errorf("database ping failed: %w", err)
			}
			if _, err := exec.LookPath(cfg.Runtime.DaprBin); err != nil {
				return fmt.Errorf("dapr binary %q not found: %w", cfg.Runtime.DaprBin, err)
			}
			workspace := cfg.Runtime.Workspace
			if workspace == "" {
				workspace = runtime.DefaultWorkspace()
			}
			if err := os.MkdirAll(workspace, 0o755); err != nil {
				return fmt.Errorf("runtime workspace is unavailable: %w", err)
			}
			f, err := os.CreateTemp(workspace, ".ready-*")
			if err != nil {
				return fmt.Errorf("runtime workspace is not writable: %w", err)
			}
			name := f.Name()
			_ = f.Close()
			_ = os.Remove(name)
			return fileStorage.Health(ctx)
		},
		AuthToken:          cfg.Auth.Token,
		AuthOperator:       cfg.Auth.Operator,
		CORSAllowOrigins:   cfg.Server.CORSAllowOrigins,
		TrustedProxies:     cfg.Server.TrustedProxies,
		MaxJSONBody:        cfg.Server.MaxJSONBody,
		MaxUploadBody:      cfg.Server.MaxUploadBody,
		MaxFileBytes:       cfg.Server.MaxFileBytes,
		MultipartMemory:    cfg.Server.MaxMultipartMemory,
		RateLimitPerSecond: rateLimitPerSecond(cfg),
		RateLimitBurst:     rateLimitBurst(cfg),
		Metrics:            registry,
	}

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           router.New(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout.D(),
		WriteTimeout:      cfg.Server.WriteTimeout.D(),
		IdleTimeout:       cfg.Server.IdleTimeout.D(),
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("server starting", "addr", cfg.Addr(), "mode", cfg.Server.Mode,
			"deploy", cfg.Deploy.Mode, "repository", cfg.Repository.Type, "auth", cfg.Auth.Token != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	exitCode := 0
	select {
	case err := <-serverErr:
		logger.Error("server run failed", "error", err)
		exitCode = 1
	case s := <-sig:
		logger.Info("received shutdown signal, shutting down gracefully", "signal", s.String())
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout.D())
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http shutdown failed", "error", err)
	}
	// Stop background tasks and algorithm processes before closing the database.
	stopLife()
	rtMgr.Stop()
	if err := sqlDB.Close(); err != nil {
		logger.Warn("close db failed", "error", err)
	}
	logger.Info("server exited")
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

func rateLimitPerSecond(cfg *config.Config) float64 {
	if !cfg.Server.RateLimit.Enabled {
		return 0
	}
	return cfg.Server.RateLimit.PerSecond
}

func rateLimitBurst(cfg *config.Config) int {
	if !cfg.Server.RateLimit.Enabled {
		return 0
	}
	return cfg.Server.RateLimit.Burst
}

func setupLogger(levelStr string) {
	var level slog.Level
	switch levelStr {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	logger.SetLevel(level)
}
