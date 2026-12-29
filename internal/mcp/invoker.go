package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/discohaus/discopanel/internal/metrics"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

const (
	// Fits MaxInlineFileBytes (10 MiB) plus base64 expansion and JSON envelope overhead.
	defaultMaxResponseBytes = 16 << 20
	// Cap raw JSON text returned directly from api_call_* tools to protect client context windows.
	maxAPIToolOutputBytes = 512 << 10
)

// Caller captures the authenticated HTTP caller for in-process RPC dispatch.
type Caller struct {
	User         *v1.User
	AuthHeader   string
	RemoteAddr   string
	SourcePrefix string
}

type callerContextKey struct{}

func withCaller(ctx context.Context, caller Caller) context.Context {
	return context.WithValue(ctx, callerContextKey{}, caller)
}

func callerFromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerContextKey{}).(Caller)
	return c, ok
}

// RPCError represents a ConnectRPC error returned from an in-process call.
type RPCError struct {
	Code    string
	Message string
	Status  int
}

func (e *RPCError) Error() string {
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("rpc failed with status %d", e.Status)
}

// Invoker dispatches a discopanel.v1 JSON ConnectRPC call on behalf of a caller.
type Invoker interface {
	Call(ctx context.Context, caller Caller, procedure string, body []byte) ([]byte, error)
}

// HTTPInvoker executes ConnectRPC unary requests in-process against rpcMux.
type HTTPInvoker struct {
	handler          http.Handler
	catalog          *Catalog
	maxResponseBytes int
}

// NewHTTPInvoker creates an in-process ConnectRPC invoker restricted to cataloged procedures.
func NewHTTPInvoker(handler http.Handler, catalog *Catalog) *HTTPInvoker {
	return &HTTPInvoker{
		handler:          handler,
		catalog:          catalog,
		maxResponseBytes: defaultMaxResponseBytes,
	}
}

func (i *HTTPInvoker) Call(ctx context.Context, caller Caller, procedure string, body []byte) ([]byte, error) {
	if IsDeniedProcedure(procedure) {
		return nil, fmt.Errorf("procedure %s is blocked for MCP and DiscoAI invocation", procedure)
	}
	if _, ok := i.catalog.Resolve(procedure); !ok {
		return nil, fmt.Errorf("unknown procedure: %s", procedure)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		body = []byte("{}")
	}

	reqCtx := ctx
	if caller.SourcePrefix != "" {
		reqCtx = metrics.WithSourcePrefix(reqCtx, caller.SourcePrefix)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, procedure, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to build RPC request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if caller.AuthHeader != "" {
		req.Header.Set("Authorization", caller.AuthHeader)
	}
	if caller.RemoteAddr != "" {
		req.RemoteAddr = caller.RemoteAddr
	} else {
		req.RemoteAddr = "127.0.0.1:0"
	}

	rec := newLimitedRecorder(i.maxResponseBytes)
	i.handler.ServeHTTP(rec, req)

	if rec.overflow {
		return nil, fmt.Errorf("RPC response exceeded maximum size of %d bytes", i.maxResponseBytes)
	}

	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}

	respBody := rec.buf.Bytes()
	if status != http.StatusOK {
		var ce struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(respBody, &ce); err == nil && (ce.Code != "" || ce.Message != "") {
			return nil, &RPCError{Code: ce.Code, Message: ce.Message, Status: status}
		}
		return nil, &RPCError{
			Status:  status,
			Message: string(bytes.TrimSpace(respBody)),
		}
	}

	return append([]byte(nil), respBody...), nil
}

// callJSON marshals reqObj (or {} if nil) and dispatches it using the caller stored in ctx.
func callJSON(ctx context.Context, invoker Invoker, procedure string, reqObj any) ([]byte, error) {
	caller, ok := callerFromContext(ctx)
	if !ok {
		return nil, errors.New("missing authenticated caller context")
	}
	var body []byte
	if reqObj != nil {
		var err error
		body, err = json.Marshal(reqObj)
		if err != nil {
			return nil, fmt.Errorf("invalid request arguments: %w", err)
		}
	}
	return invoker.Call(ctx, caller, procedure, body)
}

type limitedRecorder struct {
	header   http.Header
	status   int
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func newLimitedRecorder(limit int) *limitedRecorder {
	return &limitedRecorder{
		header: make(http.Header),
		limit:  limit,
	}
}

func (r *limitedRecorder) Header() http.Header {
	return r.header
}

func (r *limitedRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *limitedRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.limit > 0 && r.buf.Len()+len(p) > r.limit {
		r.overflow = true
		return len(p), nil
	}
	return r.buf.Write(p)
}
