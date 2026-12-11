package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/app"
	"algorithm-platform/pkg/response"
)

// SyncExportHandler serves the central deployment's pull API.
type SyncExportHandler struct {
	app app.SyncApp
}

// NewSyncExportHandler creates the central-side sync handler.
func NewSyncExportHandler(a app.SyncApp) *SyncExportHandler {
	return &SyncExportHandler{app: a}
}

// Snapshot returns the full central snapshot as raw JSON (machine-to-machine, no envelope).
func (h *SyncExportHandler) Snapshot(c *gin.Context) {
	snap, err := h.app.Snapshot(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, snap)
}

// DownloadFile streams one version file to the offline node.
// Query parameters: versionId, name.
func (h *SyncExportHandler) DownloadFile(c *gin.Context) {
	rc, f, err := h.app.OpenFile(c.Request.Context(), c.Query("versionId"), c.Query("name"))
	if err != nil {
		respondError(c, err)
		return
	}
	defer rc.Close()
	c.DataFromReader(http.StatusOK, f.Size, f.ContentType, rc, nil)
}

// SyncPullHandler triggers a pull on an offline deployment.
type SyncPullHandler struct {
	app app.SyncApp
}

// NewSyncPullHandler creates the offline-side sync handler.
func NewSyncPullHandler(a app.SyncApp) *SyncPullHandler {
	return &SyncPullHandler{app: a}
}

// Pull mirrors the central data into the local deployment. It uses the standard response
// envelope because this endpoint is triggered from the UI, unlike the machine-to-machine
// snapshot/file endpoints.
func (h *SyncPullHandler) Pull(c *gin.Context) {
	res, err := h.app.Pull(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	response.Success(c, res)
}
