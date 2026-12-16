package router

import (
	"github.com/gin-gonic/gin"
)

// registerRoutes is the single place where HTTP endpoints are bound to controllers.
// Keeping routing here lets handlers stay pure controller logic.
func registerRoutes(api *gin.RouterGroup, deps *Dependencies) {
	algorithms := api.Group("/algorithms")
	{
		algorithms.POST("/register", deps.AlgorithmHandler.Register)
		algorithms.POST("/update", deps.AlgorithmHandler.Update)
		algorithms.POST("/delete", deps.AlgorithmHandler.Delete)
		algorithms.GET("/getByID/:id", deps.AlgorithmHandler.GetByID)
		algorithms.GET("/getByCode/:code", deps.AlgorithmHandler.GetByCode)
		algorithms.GET("/getByList", deps.AlgorithmHandler.List)
	}

	versions := api.Group("/versions")
	{
		versions.POST("/create", deps.VersionHandler.Create)
		versions.POST("/update/:id", deps.VersionHandler.Update)
		versions.GET("/getByID/:id", deps.VersionHandler.GetByID)
		versions.GET("/getByList", deps.VersionHandler.List)
		// Status transitions: publish/archive need runtime coordination and are orchestrated by the application layer.
		versions.POST("/:id/publish", deps.VersionHandler.Publish)
		versions.POST("/:id/archive", deps.VersionHandler.Archive)
		// Change logs.
		versions.GET("/getChangeLog/:id", deps.VersionHandler.ListChangeLog)
		// Version files (each version owns an independent set).
		versions.POST("/:id/uploadFile", deps.VersionHandler.UploadFile)
		versions.GET("/:id/getFileURL", deps.VersionHandler.GetFileURL)
		versions.GET("/:id/downloadBatch", deps.VersionHandler.DownloadBatch)
		versions.POST("/:id/deleteFile", deps.VersionHandler.DeleteFile)
	}

	info := api.Group("/info")
	{
		info.GET("/algorithms/:id", deps.InfoHandler.GetAlgorithmInfo)
		info.GET("/dashboard", deps.InfoHandler.GetDashboardStats)
	}

	// Sync endpoints are mounted by deployment mode: the central node exports, the offline node pulls.
	// Register them before the generic /:code wildcard so the static /sync prefix always wins.
	sync := api.Group("/sync")
	if deps.SyncExportHandler != nil {
		sync.GET("/snapshot", deps.SyncExportHandler.Snapshot)
		sync.GET("/files", deps.SyncExportHandler.DownloadFile)
	}
	if deps.SyncPullHandler != nil {
		sync.POST("/pull", deps.SyncPullHandler.Pull)
	}

	if deps.ExecutionHandler != nil {
		api.POST("/:code/:method", deps.ExecutionHandler.InvokeGeneric)
		api.GET("/:code/metadata", deps.ExecutionHandler.Metadata) // Algorithm self-description.
		api.GET("/:code/contract", deps.ExecutionHandler.Contract) // Platform-side structured method contract.
	}
}
