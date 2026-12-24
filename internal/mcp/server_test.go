package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testTools() []Tool {
	return []Tool{{
		Name: "echo", Title: "Echo", Description: "Echo the text argument.",
		InputSchema: map[string]any{"type": "object"},
		Annotations: Annotations{ReadOnlyHint: true},
		Call: func(_ context.Context, arguments json.RawMessage) Result {
			var input struct {
				Text string `json:"text"`
			}
			if err := DecodeArguments(arguments, &input); err != nil {
				return Result{Text: err.Error(), IsError: true}
			}
			return Result{Text: input.Text}
		},
	}}
}

func serve(t *testing.T, method, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	for key, value := range header {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	server := &Server{Name: "test", Version: "1", Instructions: "Use echo."}
	server.ServeHTTP(response, request, testTools())
	return response
}

func TestServerProtocol(t *testing.T) {
	cases := []struct {
		name, method, body string
		header             map[string]string
		status             int
		contains           []string
	}{
		{"initialize negotiates a supported version", http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, nil, 200, []string{`"protocolVersion":"2025-03-26"`, `"instructions":"Use echo."`, `"tools":{"listChanged":false}`}},
		{"initialize offers the newest for an unknown version", http.MethodPost, `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2099-01-01"}}`, nil, 200, []string{`"protocolVersion":"` + SupportedVersions[0] + `"`, `"id":"a"`}},
		{"ping", http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, nil, 200, []string{`"result":{}`}},
		{"tools/list", http.MethodPost, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, nil, 200, []string{`"name":"echo"`, `"title":"Echo"`, `"readOnlyHint":true`}},
		{"tools/call", http.MethodPost, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`, nil, 200, []string{`"text":"hi"`, `"isError":false`}},
		{"tools/call without arguments", http.MethodPost, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"echo"}}`, nil, 200, []string{`"isError":false`}},
		{"tools/call with an unknown argument", http.MethodPost, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"echo","arguments":{"txt":"hi"}}}`, nil, 200, []string{`"isError":true`, "unknown field"}},
		{"unknown tool", http.MethodPost, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nope"}}`, nil, 200, []string{`"code":-32602`}},
		{"bad params", http.MethodPost, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":[1]}`, nil, 200, []string{`"code":-32602`}},
		{"unknown method", http.MethodPost, `{"jsonrpc":"2.0","id":9,"method":"resources/list"}`, nil, 200, []string{`"code":-32601`}},
		{"notification", http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil, 202, nil},
		{"client response", http.MethodPost, `{"jsonrpc":"2.0","id":10,"result":{}}`, nil, 202, nil},
		{"batch", http.MethodPost, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil, 400, []string{"batches"}},
		{"parse error", http.MethodPost, `{"jsonrpc":`, nil, 400, []string{`"code":-32700`}},
		{"two messages", http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"ping"} {}`, nil, 400, []string{`"code":-32700`}},
		{"wrong version", http.MethodPost, `{"jsonrpc":"1.0","id":1,"method":"ping"}`, nil, 400, []string{`"code":-32600`}},
		{"no method", http.MethodPost, `{"jsonrpc":"2.0","id":1}`, nil, 400, []string{`"code":-32600`}},
		{"unsupported protocol header", http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"MCP-Protocol-Version": "2024-01-01"}, 400, []string{"unsupported MCP-Protocol-Version"}},
		{"supported protocol header", http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"MCP-Protocol-Version": "2025-11-25"}, 200, nil},
		{"GET has no stream", http.MethodGet, ``, nil, 405, nil},
		{"DELETE has no session", http.MethodDelete, ``, nil, 405, nil},
		{"PUT", http.MethodPut, ``, nil, 405, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := serve(t, tc.method, tc.body, tc.header)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			for _, want := range tc.contains {
				if !strings.Contains(response.Body.String(), want) {
					t.Fatalf("response lacks %q: %s", want, response.Body)
				}
			}
			if tc.status == 202 && response.Body.Len() != 0 {
				t.Fatalf("202 response has a body: %s", response.Body)
			}
		})
	}
}

func TestServerRejectsOversizedRequest(t *testing.T) {
	response := serve(t, http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"`+strings.Repeat("a", MaxRequestBytes)+`"}}`, nil)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request = %d", response.Code)
	}
}

func TestDecodeArgumentsRejectsTrailingData(t *testing.T) {
	var input struct{}
	if err := DecodeArguments(json.RawMessage(`{} {}`), &input); err == nil {
		t.Fatal("trailing data was accepted")
	}
}
