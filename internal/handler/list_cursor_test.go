package handler_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/manifest"
	"algorithm-platform/internal/domain/service"
	"algorithm-platform/internal/handler"
)

// fakeAlgoSvc implements service.AlgorithmService for list-cursor tests.
type fakeAlgoSvc struct {
	gotAfterID string
}

func (f *fakeAlgoSvc) Register(context.Context, request.RegisterAlgorithmRequest) (*entity.Algorithm, error) {
	return nil, nil
}
func (f *fakeAlgoSvc) Update(context.Context, string, request.UpdateAlgorithmRequest) (*entity.Algorithm, error) {
	return nil, nil
}
func (f *fakeAlgoSvc) Delete(context.Context, string) error { return nil }
func (f *fakeAlgoSvc) GetByID(context.Context, string) (*entity.Algorithm, error) {
	return nil, nil
}
func (f *fakeAlgoSvc) GetByCode(context.Context, string) (*entity.Algorithm, error) {
	return nil, nil
}
func (f *fakeAlgoSvc) List(_ context.Context, req request.ListAlgorithmRequest) ([]entity.Algorithm, int, error) {
	f.gotAfterID = req.AfterID
	return []entity.Algorithm{{ID: "algo-a"}, {ID: "algo-b"}}, 42, nil
}
func (f *fakeAlgoSvc) GetContract(context.Context, string) ([]manifest.MethodSpec, error) {
	return nil, nil
}

var _ service.AlgorithmService = (*fakeAlgoSvc)(nil)

// fakeVerSvc implements service.VersionService for list-cursor tests.
type fakeVerSvc struct {
	gotAfterID string
}

func (f *fakeVerSvc) Create(context.Context, request.CreateVersionRequest) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) Update(context.Context, string, request.UpdateVersionRequest) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) Delete(context.Context, string) error { return nil }
func (f *fakeVerSvc) GetByID(context.Context, string) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) AlgorithmCode(context.Context, string) (string, error) { return "", nil }
func (f *fakeVerSvc) List(_ context.Context, req request.ListVersionRequest) ([]entity.AlgorithmVersion, int, error) {
	f.gotAfterID = req.AfterID
	return []entity.AlgorithmVersion{{ID: "ver-a"}, {ID: "ver-b"}}, 7, nil
}
func (f *fakeVerSvc) ListAll(context.Context, string) ([]entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) GetActive(context.Context, string) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) Publish(context.Context, string, string) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) Archive(context.Context, string, string) (*entity.AlgorithmVersion, error) {
	return nil, nil
}
func (f *fakeVerSvc) RevertPublish(context.Context, string, string, string) error { return nil }
func (f *fakeVerSvc) UploadFile(context.Context, string, request.UploadFileInput, string) (*entity.AlgorithmFile, error) {
	return nil, nil
}
func (f *fakeVerSvc) UploadFiles(context.Context, string, []request.UploadFileInput, string) ([]*entity.AlgorithmFile, error) {
	return nil, nil
}
func (f *fakeVerSvc) DeleteFile(context.Context, string, string, string) error { return nil }
func (f *fakeVerSvc) GetFileURL(context.Context, string, string) (string, error) {
	return "", nil
}
func (f *fakeVerSvc) BatchDownloadFiles(context.Context, string, []string) (io.ReadCloser, string, error) {
	return nil, "", nil
}
func (f *fakeVerSvc) ListChangeLog(_ context.Context, _ string, _, _ int, afterID string) ([]entity.VersionChangeLog, int, error) {
	f.gotAfterID = afterID
	return []entity.VersionChangeLog{{ID: "log-a"}, {ID: "log-b"}}, 3, nil
}

var _ service.VersionService = (*fakeVerSvc)(nil)

func decodeResponse(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var out struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	return out.Data
}

func TestAlgorithmListReturnsNextID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &fakeAlgoSvc{}
	h := handler.NewAlgorithmHandler(svc)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/algorithms/getByList?afterId=cursor-9&limit=2", nil)

	h.List(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if svc.gotAfterID != "cursor-9" {
		t.Fatalf("afterId = %q, want cursor-9", svc.gotAfterID)
	}
	data := decodeResponse(t, w)
	if data["nextId"] != "algo-b" {
		t.Fatalf("nextId = %v, want algo-b", data["nextId"])
	}
}

func TestVersionListReturnsNextID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &fakeVerSvc{}
	h := handler.NewVersionHandler(svc, 0)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/versions?algorithmId=a1&afterId=v-9", nil)

	h.List(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if svc.gotAfterID != "v-9" {
		t.Fatalf("afterId = %q, want v-9", svc.gotAfterID)
	}
	data := decodeResponse(t, w)
	if data["nextId"] != "ver-b" {
		t.Fatalf("nextId = %v, want ver-b", data["nextId"])
	}
}

func TestChangeLogListReturnsNextID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &fakeVerSvc{}
	h := handler.NewVersionHandler(svc, 0)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/versions/ver-1/changelog?afterId=log-9", nil)
	c.Params = gin.Params{{Key: "id", Value: "ver-1"}}

	h.ListChangeLog(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if svc.gotAfterID != "log-9" {
		t.Fatalf("afterId = %q, want log-9", svc.gotAfterID)
	}
	data := decodeResponse(t, w)
	if data["nextId"] != "log-b" {
		t.Fatalf("nextId = %v, want log-b", data["nextId"])
	}
}

func TestVersionListResponseKeepsPagingFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := handler.NewVersionHandler(&fakeVerSvc{}, 0)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/versions?algorithmId=a1&limit=2&offset=4", nil)

	h.List(c)
	data := decodeResponse(t, w)
	if data["limit"] != float64(2) || data["offset"] != float64(4) || data["total"] != float64(7) {
		t.Fatalf("paging fields = %v, want limit=2 offset=4 total=7", data)
	}
}
