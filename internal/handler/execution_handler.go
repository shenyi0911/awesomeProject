package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"algorithm-platform/internal/app"
	"algorithm-platform/internal/cluster"
	"algorithm-platform/pkg/response"
)

// invokeNamePattern restricts code/method path segments to safe URL characters (dots allowed for versioned method names).
var invokeNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validInvokeName rejects empty values, unsafe characters and traversal sequences.
func validInvokeName(v string) bool {
	return invokeNamePattern.MatchString(v) && !strings.Contains(v, "..")
}

// ExecutionHandler exposes the algorithm execution layer over HTTP.
// Routes: POST /{code}/{method}, GET /{code}/metadata, GET /{code}/contract.
// Session handling, release gating, forwarding and response decoration are orchestrated by app.InvokeApp.
type ExecutionHandler struct {
	inv app.InvokeApp
}

// NewExecutionHandler creates the execution-layer handler.
func NewExecutionHandler(inv app.InvokeApp) *ExecutionHandler {
	return &ExecutionHandler{inv: inv}
}

// InvokeGeneric forwards /api/v1/{code}/{method} to Dapr invoke {code}/method/{method}.
func (h *ExecutionHandler) InvokeGeneric(c *gin.Context) {
	code := c.Param("code")
	method := c.Param("method")
	if code == "" {
		response.Error(c, response.CodeBadRequest, "missing algorithm code; usage: POST /api/v1/{code}/{method}")
		return
	}
	if method == "" {
		response.Error(c, response.CodeBadRequest, "missing method name; usage: POST /api/v1/{code}/{method} (method names are defined by each algorithm)")
		return
	}
	if method == "metadata" {
		response.Error(c, response.CodeBadRequest, "use GET /api/v1/{code}/metadata to fetch metadata")
		return
	}
	if !validInvokeName(code) || !validInvokeName(method) {
		response.Error(c, response.CodeBadRequest, "invalid algorithm code or method name")
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.Error(c, response.CodeBadRequest, "read request body failed (possibly exceeds the size limit): "+err.Error())
		return
	}

	res, err := h.inv.Invoke(c.Request.Context(), code, method, body, c.GetHeader("X-Session-Id"))
	if err != nil {
		respondError(c, err)
		return
	}
	if res.SessionID != "" {
		c.Header("X-Session-Id", res.SessionID)
	}
	c.Data(res.Status, "application/json; charset=utf-8", res.Body)
}

// Metadata proxies the algorithm's self-description endpoint.
func (h *ExecutionHandler) Metadata(c *gin.Context) {
	code := c.Param("code")
	if !validInvokeName(code) {
		response.Error(c, response.CodeBadRequest, "invalid algorithm code")
		return
	}
	body, status, err := h.inv.Metadata(c.Request.Context(), code)
	if err != nil {
		respondError(c, err)
		return
	}
	c.Data(status, "application/json; charset=utf-8", body)
}

// Contract returns the platform-side structured method contract (algorithm-agnostic, no process needed).
func (h *ExecutionHandler) Contract(c *gin.Context) {
	code := c.Param("code")
	if !validInvokeName(code) {
		response.Error(c, response.CodeBadRequest, "invalid algorithm code")
		return
	}
	methods, err := h.inv.Contract(c.Request.Context(), code)
	if err != nil {
		respondError(c, err)
		return
	}
	capabilities := make([]string, 0, len(methods))
	for _, m := range methods {
		capabilities = append(capabilities, m.Name)
	}
	response.Success(c, gin.H{
		"capabilities": capabilities,
		"methods":      methods,
	})
}

// InternalInvoke accepts a signed node-to-node invocation. The receiver deliberately
// calls the local-only application path: SessionService.Resolve and CheckLease re-check
// authoritative ownership and fencing before the local Runtime can execute. It never forwards.
func (h *ExecutionHandler) InternalInvoke(c *gin.Context) {
	var req struct {
		Code      string `json:"code"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId"`
		Body      []byte `json:"body"`
	}
	mediaType, _, mediaErr := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if mediaErr != nil || mediaType != "application/json" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "internal invocation requires application/json"})
		return
	}
	// Read limit+1 bytes through MaxBytesReader so oversized trailing whitespace or a
	// chunked request cannot be mistaken for clean EOF by the JSON decoder.
	body, readErr := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, cluster.DefaultMaxBody))
	if readErr != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "internal invocation body exceeds limit"})
		return
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.SessionID == "" || !validInvokeName(req.Code) || !validInvokeName(req.Method) || req.Method == "metadata" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid internal invocation"})
		return
	}
	// Reject trailing JSON values instead of silently accepting an ambiguous signed payload.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid internal invocation"})
		return
	}
	result, err := h.inv.InvokeLocal(c.Request.Context(), req.Code, req.Method, req.Body, req.SessionID)
	if err != nil {
		respondError(c, err)
		return
	}
	if result == nil || result.SessionID != req.SessionID || result.Status < 100 || result.Status > 599 {
		c.JSON(http.StatusBadGateway, gin.H{"error": "local invocation returned an invalid result"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"body": result.Body, "status": result.Status, "sessionId": result.SessionID})
}
