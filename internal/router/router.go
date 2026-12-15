package router

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/cluster"
	"algorithm-platform/internal/handler"
	"algorithm-platform/internal/metrics"
	"algorithm-platform/internal/middleware"
	"algorithm-platform/pkg/logger"
	"algorithm-platform/pkg/response"
)

// readinessTimeout bounds a single readiness probe.
const readinessTimeout = 5 * time.Second

// Dependencies holds the handlers and middleware options used to build the router.
type Dependencies struct {
	AlgorithmHandler *handler.AlgorithmHandler
	VersionHandler   *handler.VersionHandler
	InfoHandler      *handler.InfoHandler
	ExecutionHandler *handler.ExecutionHandler
	// SyncExportHandler is set on the central deployment; SyncPullHandler on the offline one.
	SyncExportHandler *handler.SyncExportHandler
	SyncPullHandler   *handler.SyncPullHandler
	// DeployMode is reported by /health so the frontend can show offline-only actions.
	DeployMode string

	// Readiness checks downstream dependencies (database, object storage) for /ready.
	Readiness func(context.Context) error

	AuthToken        string
	AuthOperator     string
	CORSAllowOrigins []string
	MaxJSONBody      int64
	MaxUploadBody    int64
	MaxFileBytes     int64
	MultipartMemory  int64
	TrustedProxies   []string
	// RateLimitPerSecond / RateLimitBurst configure the per-IP token bucket; <=0 disables it.
	RateLimitPerSecond float64
	RateLimitBurst     int
	Metrics            *metrics.Metrics
	InternalVerifier   *cluster.Verifier
}

// New creates and configures the Gin engine.
func New(deps *Dependencies) *gin.Engine {
	engine := gin.New()
	// Empty means "trust no proxy": ClientIP falls back to the remote address unless a reverse
	// proxy is explicitly listed here.
	engine.SetTrustedProxies(deps.TrustedProxies)
	if deps.MultipartMemory > 0 {
		engine.MaxMultipartMemory = deps.MultipartMemory
	}
	// Middleware order: Recovery -> RequestID -> AccessLog -> CORS -> BodyLimit -> Auth.
	engine.Use(middleware.Recovery())
	engine.Use(middleware.RequestID())
	engine.Use(middleware.AccessLog())
	engine.Use(middleware.Metrics(deps.Metrics))
	engine.Use(middleware.CORS(deps.CORSAllowOrigins))
	engine.Use(middleware.BodyLimitWithInternal(deps.MaxJSONBody, deps.MaxUploadBody, cluster.DefaultMaxBody))
	engine.Use(middleware.RateLimit(deps.RateLimitPerSecond, deps.RateLimitBurst))
	if deps.AuthToken != "" {
		engine.Use(middleware.BearerAuth(deps.AuthToken, deps.AuthOperator))
	} else {
		logger.Warn("API authentication is disabled (auth.token is empty); use only in internal/dev environments")
	}

	// Health check (BearerAuth already allows /health).
	engine.GET("/health", func(c *gin.Context) {
		response.Success(c, gin.H{"status": "up", "deployMode": deps.DeployMode})
	})
	if deps.Metrics != nil {
		engine.GET("/metrics", gin.WrapH(deps.Metrics.Handler()))
	}
	// Readiness check: liveness stays independent of downstream dependencies.
	engine.GET("/ready", func(c *gin.Context) {
		if deps.Readiness != nil {
			ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
			defer cancel()
			if err := deps.Readiness(ctx); err != nil {
				logger.Warn("readiness check failed", "error", err)
				response.Error(c, response.CodeServiceUnavailable, "not ready")
				return
			}
		}
		response.Success(c, gin.H{"status": "ready"})
	})

	// Internal invoke is isolated from the public API and is enabled only when a verifier is configured.
	if deps.ExecutionHandler != nil && deps.InternalVerifier != nil {
		engine.POST(cluster.InternalInvokePath, cluster.RequireInternal(), deps.InternalVerifier.Middleware(), deps.ExecutionHandler.InternalInvoke)
	}

	api := engine.Group("/api/v1")
	registerRoutes(api, deps)

	engine.NoRoute(func(c *gin.Context) {
		response.Error(c, response.CodeNotFound, "route not found")
	})
	return engine
}
