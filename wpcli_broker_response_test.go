package stepanel

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/diagnostics"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// Exercise the real socket client, response decoding and customer diagnosis.
func TestWordPressBrokerResponseClassification(t *testing.T) {
	for _, tc := range []struct{ category, want string }{
		{"database_authentication", "failed"}, {"database_missing", "failed"},
		{"database_tables", "failed"}, {"database_permissions", "failed"}, {"database_unavailable", "failed"}, {"execution", "unknown"},
		{"validation", "unknown"}, {"timeout", "unknown"}, {"", "unknown"},
		{"future_category", "unknown"}, {"invalid_response", "unknown"}, {"missing_response", "unknown"}, {"missing_provenance", "unknown"}, {"future_version", "unknown"},
	} {
		t.Run(tc.category, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "broker.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			t.Setenv("STEPANEL_LAB_DIRECT_ROOT_BROKER", "1")
			t.Setenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE", "1")
			t.Setenv("STEPANEL_LAB_ROOT_BROKER_SOCKET", socket)
			done := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				var request rootbroker.Request
				if err := json.NewDecoder(conn).Decode(&request); err != nil {
					done <- err
					return
				}
				response := rootbroker.Response{OK: false, ErrorCategory: tc.category, Observation: diagnostics.TenantWordPress(tc.category), Error: "raw private helper output"}
				if tc.category == "missing_provenance" {
					response.ErrorCategory = "database_authentication"
					response.Observation = nil
				}
				if tc.category == "future_version" {
					response.ErrorCategory = "database_authentication"
					response.Observation = diagnostics.TenantWordPress(response.ErrorCategory)
					response.Observation.Version = 2
				}
				if tc.category == "invalid_response" {
					response = rootbroker.Response{OK: true, Details: json.RawMessage("null")}
				}
				if tc.category == "missing_response" {
					response = rootbroker.Response{OK: true}
				}
				done <- json.NewEncoder(conn).Encode(response)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = runWordPress(ctx, Config{Production: true, WebRoot: "/var/www"}, rootbroker.WordPressRequest{Site: "demo", Action: "db-check"})
			got, _ := classifyWordPressDBProbe(ctx, err)
			if got != tc.want {
				t.Fatalf("wire category %q: got %s, error %v", tc.category, got, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
