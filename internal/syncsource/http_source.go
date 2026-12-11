// Package syncsource implements the HTTP client an offline deployment uses to pull data from
// the central deployment. It is the only place that knows the central sync wire format.
package syncsource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/port"
)

// maxSnapshotBytes caps the snapshot body so a misbehaving central server cannot exhaust memory.
const maxSnapshotBytes = 256 << 20

type httpSource struct {
	baseURL string
	token   string
	client  *http.Client
}

var _ port.SyncSource = (*httpSource)(nil)

// NewHTTPSource creates a client for the central sync API. timeout bounds every request.
func NewHTTPSource(baseURL, token string, timeout time.Duration) *httpSource {
	return &httpSource{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: timeout},
	}
}

func (s *httpSource) Snapshot(ctx context.Context) (*entity.SyncSnapshot, error) {
	req, err := s.newRequest(ctx, http.MethodGet, "/api/v1/sync/snapshot")
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("central snapshot failed: http %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxSnapshotBytes {
		return nil, fmt.Errorf("central snapshot exceeds the %d byte limit", int64(maxSnapshotBytes))
	}
	var snap entity.SyncSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		return nil, fmt.Errorf("decode central snapshot failed: %w", err)
	}
	return &snap, nil
}

func (s *httpSource) OpenFile(ctx context.Context, versionID, name string) (io.ReadCloser, error) {
	q := url.Values{}
	q.Set("versionId", versionID)
	q.Set("name", name)
	req, err := s.newRequest(ctx, http.MethodGet, "/api/v1/sync/files?"+q.Encode())
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, fmt.Errorf("central file download failed: http %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	return resp.Body, nil
}

func (s *httpSource) newRequest(ctx context.Context, method, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	return req, nil
}

// readSnippet returns a short, log-safe excerpt of an error response body.
func readSnippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	return strings.TrimSpace(string(b))
}
