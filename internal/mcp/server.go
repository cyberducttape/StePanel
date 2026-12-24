// Package mcp implements the server side of the Model Context Protocol over
// its Streamable HTTP transport, as a stateless JSON-RPC endpoint: every
// request is answered with one application/json response, the server keeps
// no session, and it offers no server-initiated stream (GET and DELETE are
// refused with 405, which the transport allows).
//
// The package knows nothing about StePanel. Callers authenticate the request,
// decide which tools the caller may see, and pass them to ServeHTTP.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// Protocol versions this server speaks, newest first. A client that asks for
// another version is offered the newest.
var SupportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// MaxRequestBytes bounds one JSON-RPC message.
const MaxRequestBytes = 1 << 20

// JSON-RPC error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Annotations are hints a client may show or act on; Claude, for example,
// asks before running a tool that is not read-only. They describe the tool;
// they are never a security boundary.
type Annotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// Result is the outcome of one tool call. IsError reports a failure the
// model should see and may recover from (a refused or failed operation), as
// opposed to a protocol error.
type Result struct {
	Text    string
	IsError bool
}

// Tool is one callable tool. Call receives the raw JSON arguments and must
// validate them itself.
type Tool struct {
	Name        string
	Title       string
	Description string
	InputSchema map[string]any
	Annotations Annotations
	Call        func(ctx context.Context, arguments json.RawMessage) Result
}

// Server describes this server to clients.
type Server struct {
	Name         string
	Version      string
	Instructions string
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// ServeHTTP answers one MCP transport request from an already authenticated
// caller who may use tools. It does not check the Origin header or
// authentication; the caller does that first.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request, tools []Tool) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodGet, http.MethodDelete:
		// No server-initiated stream and no sessions to end.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "this MCP endpoint accepts POST only", http.StatusMethodNotAllowed)
		return
	default:
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if version := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version")); version != "" && !slices.Contains(SupportedVersions, version) {
		writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: "unsupported MCP-Protocol-Version " + version}})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBytes+1))
	if err != nil {
		writeRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeParseError, Message: "request body could not be read"}})
		return
	}
	if len(body) > MaxRequestBytes {
		writeRPC(w, http.StatusRequestEntityTooLarge, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: "request body is too large"}})
		return
	}
	status, response := s.handle(r.Context(), body, tools)
	if response == nil {
		w.WriteHeader(status)
		return
	}
	writeRPC(w, status, *response)
}

// handle processes one JSON-RPC message. A nil response means the message
// needs no reply (a notification or a client response): 202 Accepted.
func (s *Server) handle(ctx context.Context, body []byte, tools []Tool) (int, *rpcResponse) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return http.StatusBadRequest, &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: "JSON-RPC batches are not supported"}}
	}
	var message rpcMessage
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(&message); err != nil || decoder.More() {
		return http.StatusBadRequest, &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeParseError, Message: "request is not one JSON-RPC message"}}
	}
	if message.JSONRPC != "2.0" {
		return http.StatusBadRequest, &rpcResponse{JSONRPC: "2.0", ID: idOrNull(message.ID), Error: &rpcError{Code: codeInvalidRequest, Message: `jsonrpc must be "2.0"`}}
	}
	if message.Method == "" {
		if message.Result != nil || message.Error != nil {
			// A response to a server request; this server sends none, so
			// there is nothing to correlate it with.
			return http.StatusAccepted, nil
		}
		return http.StatusBadRequest, &rpcResponse{JSONRPC: "2.0", ID: idOrNull(message.ID), Error: &rpcError{Code: codeInvalidRequest, Message: "message has no method"}}
	}
	if len(message.ID) == 0 || string(message.ID) == "null" {
		// Notifications (initialized, cancelled, ...) need no reply.
		return http.StatusAccepted, nil
	}
	result, rpcErr := s.dispatch(ctx, message.Method, message.Params, tools)
	if rpcErr != nil {
		return http.StatusOK, &rpcResponse{JSONRPC: "2.0", ID: message.ID, Error: rpcErr}
	}
	return http.StatusOK, &rpcResponse{JSONRPC: "2.0", ID: message.ID, Result: result}
}

func (s *Server) dispatch(ctx context.Context, method string, params json.RawMessage, tools []Tool) (any, *rpcError) {
	switch method {
	case "initialize":
		var input struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := decodeParams(params, &input); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		version := SupportedVersions[0]
		if slices.Contains(SupportedVersions, input.ProtocolVersion) {
			version = input.ProtocolVersion
		}
		result := map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		return result, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		listed := make([]map[string]any, 0, len(tools))
		for _, tool := range tools {
			entry := map[string]any{
				"name":        tool.Name,
				"description": tool.Description,
				"inputSchema": tool.InputSchema,
				"annotations": tool.Annotations,
			}
			if tool.Title != "" {
				entry["title"] = tool.Title
			}
			listed = append(listed, entry)
		}
		return map[string]any{"tools": listed}, nil
	case "tools/call":
		var input struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := decodeParams(params, &input); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
		}
		index := slices.IndexFunc(tools, func(tool Tool) bool { return tool.Name == input.Name })
		if index < 0 {
			return nil, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("unknown tool %q", input.Name)}
		}
		arguments := input.Arguments
		if len(arguments) == 0 || string(arguments) == "null" {
			arguments = json.RawMessage("{}")
		}
		result := tools[index].Call(ctx, arguments)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": result.Text}},
			"isError": result.IsError,
		}, nil
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + method}
	}
}

func decodeParams(params json.RawMessage, target any) error {
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := json.Unmarshal(params, target); err != nil {
		return errors.New("invalid params")
	}
	return nil
}

func idOrNull(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

func writeRPC(w http.ResponseWriter, status int, response rpcResponse) {
	data, err := json.Marshal(response)
	if err != nil {
		http.Error(w, "response could not be encoded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data) // best-effort: the client may have gone away
}

// DecodeArguments decodes tool arguments strictly: unknown fields are
// refused so a misspelt argument is reported instead of silently ignored.
func DecodeArguments(arguments json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if decoder.More() {
		return errors.New("invalid arguments: trailing data")
	}
	return nil
}
