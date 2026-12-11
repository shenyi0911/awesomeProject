package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/domain/do/entity"
)

type fakeSyncApp struct {
	snapshot *entity.SyncSnapshot
	snapErr  error
	result   *entity.SyncResult
	pullErr  error
	openBody string
	openFile *entity.AlgorithmFile
	openErr  error

	gotVersionID string
	gotName      string
}

func (f *fakeSyncApp) Snapshot(context.Context) (*entity.SyncSnapshot, error) {
	return f.snapshot, f.snapErr
}

func (f *fakeSyncApp) OpenFile(_ context.Context, versionID, name string) (io.ReadCloser, *entity.AlgorithmFile, error) {
	f.gotVersionID, f.gotName = versionID, name
	if f.openErr != nil {
		return nil, nil, f.openErr
	}
	return io.NopCloser(strings.NewReader(f.openBody)), f.openFile, nil
}

func (f *fakeSyncApp) Pull(context.Context) (*entity.SyncResult, error) {
	return f.result, f.pullErr
}

func TestSyncSnapshotReturnsRawJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	app := &fakeSyncApp{snapshot: &entity.SyncSnapshot{
		Algorithms: []entity.SyncAlgorithm{{
			Algorithm: entity.Algorithm{ID: "algo-1", Code: "demo", Name: "demo"},
		}},
	}}
	r := gin.New()
	r.GET("/sync/snapshot", NewSyncExportHandler(app).Snapshot)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sync/snapshot", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got entity.SyncSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if len(got.Algorithms) != 1 || got.Algorithms[0].Code != "demo" {
		t.Fatalf("snapshot = %+v", got)
	}
}

func TestSyncDownloadFileStreamsBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	app := &fakeSyncApp{
		openBody: "hello",
		openFile: &entity.AlgorithmFile{Name: "a.txt", Size: 5, ContentType: "text/plain"},
	}
	r := gin.New()
	r.GET("/sync/files", NewSyncExportHandler(app).DownloadFile)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sync/files?versionId=v1&name=a.txt", nil))
	if w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("status/body = %d/%q", w.Code, w.Body.String())
	}
	if app.gotVersionID != "v1" || app.gotName != "a.txt" {
		t.Fatalf("handler forwarded versionId=%q name=%q", app.gotVersionID, app.gotName)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", ct)
	}
}

func TestSyncPullReturnsSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	app := &fakeSyncApp{result: &entity.SyncResult{AlgorithmsUpdated: 2, FilesDownloaded: 3}}
	r := gin.New()
	r.POST("/sync/pull", NewSyncPullHandler(app).Pull)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync/pull", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	// Pull is UI-facing and uses the standard envelope: {code,message,data}.
	var body struct {
		Code int               `json:"code"`
		Data entity.SyncResult `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Code != 0 {
		t.Fatalf("code = %d, want 0", body.Code)
	}
	if body.Data.AlgorithmsUpdated != 2 || body.Data.FilesDownloaded != 3 {
		t.Fatalf("result = %+v", body.Data)
	}
}
