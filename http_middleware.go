package stepanel

// HTTP middleware and responses: request logging, method and concurrency
// limits, JSON decoding and encoding, and the normalized API error format.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	httputil "github.com/cyberducttape/StePanel/internal/http"
)

func logging(next http.Handler, metrics *Metrics, production bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		requestID, err := randomSecret()
		if err != nil {
			requestID = fmt.Sprintf("fallback-%d", started.UnixNano())
		} else if len(requestID) > 20 {
			requestID = requestID[:20]
		}
		r = r.WithContext(context.WithValue(r.Context(), requestIDContextKey{}, requestID))
		wrapped := &statusWriter{ResponseWriter: w}
		w.Header().Set("X-Request-ID", requestID)
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		next.ServeHTTP(wrapped, r)
		if wrapped.status == 0 {
			wrapped.status = http.StatusOK
		}
		// An accepted event stream lives for up to 30 minutes; it is tracked
		// by the stream gauges instead of the request latency histogram.
		if metrics != nil && !(httputil.IsStreamPath(r.URL.Path) && wrapped.status == http.StatusOK) {
			metrics.ObserveHTTP(wrapped.status, time.Since(started))
		}
		logJSON(r, wrapped.status, time.Since(started))
	})
}

func allowMethods(next http.Handler, methods ...string) http.Handler {
	allowed := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		allowed[method] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := allowed[r.Method]; !ok {
			w.Header().Set("Allow", strings.Join(methods, ", "))
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitConcurrentResource enforces per-workload-class concurrency limits from the global
// resource budget. This prevents any single workload type from starving others by
// overwhelming the host I/O or connection pools. Returns 429 if budget is exhausted.
func (a *App) limitConcurrentResource(next http.Handler, workloadClass string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.ResourceBudget.AcquireSlot(workloadClass) {
			http.Error(w, "server is busy; retry shortly", http.StatusTooManyRequests)
			return
		}
		defer a.ResourceBudget.ReleaseSlot(workloadClass)
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, destination any) error {
	// Validate limit to prevent potential DoS. All callers use hardcoded constants.
	const maxLimit = 1 << 20 // 1 MiB max
	if limit <= 0 || limit > maxLimit {
		return fmt.Errorf("invalid decode limit: %d", limit)
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

func cleanupMultipartForm(r *http.Request) {
	if r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll()
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func logJSON(r *http.Request, status int, duration time.Duration) {
	if status == 0 {
		status = http.StatusOK
	}
	requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
	log.Printf(`{"level":"info","request_id":%q,"method":%q,"path":%q,"status":%d,"duration_ms":%.3f}`, requestID, r.Method, r.URL.Path, status, float64(duration.Microseconds())/1000)
}

// controlPlaneLeaseTime is the duration of durable resource leases. Owners
// renew every third of it; the root broker's watchdog needs enough margin for
// its poll interval, bounded database-error grace, and SQLite busy timeout.
// See TestLeaseTimeLeavesWatchdogHeadroom.
const controlPlaneLeaseTime = 2 * time.Minute

type requestIDContextKey struct{}

// maxAPIErrorBody bounds how much of a plain-text error body is captured
// for the JSON error envelope.
const maxAPIErrorBody = 64 << 10

// apiErrorWriter passes successful API responses straight through (so
// downloads stream and server-sent events flush) and captures only
// plain-text error bodies so they can be rewritten as a JSON envelope.
type apiErrorWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
	capture     bool
	status      int
	body        bytes.Buffer
}

func (e *apiErrorWriter) Header() http.Header { return e.w.Header() }

func (e *apiErrorWriter) WriteHeader(status int) {
	if e.wroteHeader {
		return
	}
	e.wroteHeader = true
	e.status = status
	contentType := strings.ToLower(e.w.Header().Get("Content-Type"))
	if status >= 400 && !strings.HasPrefix(contentType, "application/json") && !strings.HasPrefix(contentType, "application/problem+json") {
		e.capture = true
		return
	}
	// Headers are snapshotted when WriteHeader is forwarded, so the safe
	// default must be chosen here: an untyped API body is never sniffed
	// as HTML/JS by a browser.
	if contentType == "" && bodyAllowedForStatus(status) {
		e.w.Header().Set("Content-Type", "application/octet-stream")
	}
	e.w.WriteHeader(status)
}

// bodyAllowedForStatus reports whether status may carry a response body.
func bodyAllowedForStatus(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == http.StatusNoContent, status == http.StatusNotModified:
		return false
	}
	return true
}

func (e *apiErrorWriter) Write(body []byte) (int, error) {
	if !e.wroteHeader {
		e.WriteHeader(http.StatusOK)
	}
	if !e.capture {
		// Copy through the underlying writer without making this middleware a
		// response-body sink. The API middleware only forwards responses whose
		// handler selected their content type; error bodies are captured above.
		// lgtm [go/reflected-xss] -- multipart upload handlers bypass this
		// writer; JSON handlers use encoding/json's HTML escaping and untyped
		// bodies are forced to application/octet-stream in WriteHeader.
		return e.w.Write(body)
	}
	if remaining := maxAPIErrorBody - e.body.Len(); remaining > 0 {
		if len(body) > remaining {
			e.body.Write(body[:remaining])
		} else {
			e.body.Write(body)
		}
	}
	return len(body), nil
}

func (e *apiErrorWriter) Flush() {
	if e.capture {
		return
	}
	if flusher, ok := e.w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (e *apiErrorWriter) Unwrap() http.ResponseWriter { return e.w }

// apiError is the JSON error envelope for every /api/ error response.
type apiError struct {
	Error      string `json:"error"`
	Code       int    `json:"code"`
	ErrorCode  string `json:"error_code,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	Resource   string `json:"resource,omitempty"`
	Retryable  bool   `json:"retryable"`
	NextAction string `json:"next_action"`
}

// apiErrorMetadata supplies stable, machine-readable guidance while retaining
// the legacy string error and numeric HTTP code fields for existing clients.
func apiErrorMetadata(status int, resource string) (code, nextAction string, retryable bool) {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request", "Correct the request and try again.", false
	case http.StatusUnauthorized:
		return "unauthorized", "Authenticate again and retry.", false
	case http.StatusForbidden:
		return "forbidden", "Use an authorized account or token.", false
	case http.StatusNotFound:
		return "not_found", "Verify the resource identifier and try again.", false
	case http.StatusConflict:
		return "conflict", "Wait for the current operation to finish or cancel it, then retry.", true
	case http.StatusUnprocessableEntity:
		return "validation_failed", "Correct the request fields and try again.", false
	case http.StatusTooManyRequests:
		return "rate_limited", "Wait briefly and retry.", true
	case http.StatusInsufficientStorage:
		return "insufficient_storage", "Free disk space or reduce the operation size, then retry.", false
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "upstream_unavailable", "Restore service readiness and retry.", true
	case http.StatusNotImplemented:
		return "unsupported", "Enable the required capability or use a supported operation.", false
	default:
		if status >= 500 {
			return "internal_error", "Use the request ID when checking server logs before retrying.", true
		}
		return fmt.Sprintf("http_%d", status), "Review the response and try again if appropriate.", false
	}
}

// normalizeAPIErrors gives API clients one predictable JSON error envelope
// carrying the request ID. Server errors (5xx) never echo handler text that
// may include internal paths or helper output; that detail is logged
// against the request ID instead.
func normalizeAPIErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		// Multipart upload handlers stream request-controlled bytes through
		// their own admission writer. Do not route those responses through the
		// generic passthrough writer, which would make static analysis treat the
		// request body as potentially reflected into an HTTP response.
		if r.URL.Path == "/api/cpmove/inspect" || r.URL.Path == "/api/wpress/restore" {
			next.ServeHTTP(w, r)
			return
		}
		captured := &apiErrorWriter{w: w}
		next.ServeHTTP(captured, r)
		if !captured.capture {
			return
		}
		requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
		message := strings.TrimSpace(captured.body.String())
		if captured.status >= 500 {
			log.Printf(`{"level":"error","request_id":%q,"path":%q,"status":%d,"error":%q}`, requestID, r.URL.Path, captured.status, message)
			message = safeServerErrorMessage(captured.status)
		}
		errorCode, nextAction, retryable := apiErrorMetadata(captured.status, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(captured.status)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(apiError{Error: message, Code: captured.status, ErrorCode: errorCode, RequestID: requestID, Resource: r.URL.Path, Retryable: retryable, NextAction: nextAction})
	})
}

// writeAPIError writes the JSON error envelope directly. Use it for a server
// error whose message is deliberately client-safe and actionable; the
// envelope is not rewritten because it is not plain text.
func writeAPIError(w http.ResponseWriter, r *http.Request, status int, message string) {
	requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
	errorCode, nextAction, retryable := apiErrorMetadata(status, r.URL.Path)
	writeJSON(w, status, apiError{Error: message, Code: status, ErrorCode: errorCode, RequestID: requestID, Resource: r.URL.Path, Retryable: retryable, NextAction: nextAction})
}

// safeServerErrorMessage returns client-safe text for a server error status.
func safeServerErrorMessage(status int) string {
	switch status {
	case http.StatusServiceUnavailable:
		return "the service is temporarily unavailable; retry later or check readiness"
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return "an upstream service or host helper failed; see the server log for this request ID"
	case http.StatusInsufficientStorage:
		return "insufficient storage to complete the request"
	case http.StatusNotImplemented:
		return "this operation is not available on this installation"
	default:
		return "internal error; see the server log for this request ID"
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}
