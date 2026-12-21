package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestLogger(t *testing.T) (*defaultLogger, string) {
	t.Helper()
	root := t.TempDir()
	keyPath := filepath.Join(root, "audit.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("k", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	previousKeyPath := auditKeyPath
	TestSetKeyPath(keyPath)
	t.Setenv("STEPANEL_AUDIT_KEY", "")
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	t.Cleanup(func() { TestSetKeyPath(previousKeyPath) })
	TestResetPersistenceError()
	return New(filepath.Join(root, "audit.jsonl")).(*defaultLogger), root
}

func TestLoggerRejectsSymlinkedAuditPath(t *testing.T) {
	logger, root := newTestLogger(t)
	target := filepath.Join(root, "outside.jsonl")
	if err := os.WriteFile(target, []byte("keep this file unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, logger.path); err != nil {
		t.Fatal(err)
	}
	if err := logger.Log(context.Background(), "site.create", "site-a", "created"); err == nil {
		t.Fatal("audit append followed a symlinked log path")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep this file unchanged" {
		t.Fatalf("symlink target changed: %q", data)
	}
}

func TestLoggerReturnsAuditPathInspectionFailure(t *testing.T) {
	logger, _ := newTestLogger(t)
	previous := auditStat
	auditStat = func(string) (os.FileInfo, error) { return nil, errors.New("injected audit path inspection failure") }
	t.Cleanup(func() { auditStat = previous })
	if err := logger.Log(context.Background(), "site.create", "site-a", "created"); err == nil || !strings.Contains(err.Error(), "injected audit path inspection failure") {
		t.Fatalf("audit path inspection error = %v", err)
	}
}

func TestLoggerWritesVerifiesAndFiltersSignedEvents(t *testing.T) {
	logger, _ := newTestLogger(t)
	ctx := context.Background()
	if err := logger.LogAs(ctx, "admin", "site.create", "site-a", "created"); err != nil {
		t.Fatal(err)
	}
	if err := logger.LogAs(ctx, "admin", "site.delete", "site-b", "deleted"); err != nil {
		t.Fatal(err)
	}
	if err := logger.LogAs(ctx, "operator", "site.create", "site-c", "created"); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatalf("verify signed log: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/audit?target=site-c", nil)
	resp := httptest.NewRecorder()
	logger.Events(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("filtered events status = %d body=%s", resp.Code, resp.Body)
	}
	var payload struct {
		Events    []Event `json:"events"`
		Integrity string  `json:"integrity"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Events) != 1 || payload.Events[0].Target != "site-c" || payload.Integrity != "verified" {
		t.Fatalf("filtered payload = %#v", payload)
	}

	req = httptest.NewRequest(http.MethodGet, "/audit?limit=0", nil)
	resp = httptest.NewRecorder()
	logger.Events(resp, req)
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid limit status = %d", resp.Code)
	}

	for _, raw := range []string{"501", "not-a-number"} {
		req = httptest.NewRequest(http.MethodGet, "/audit?limit="+raw, nil)
		resp = httptest.NewRecorder()
		logger.Events(resp, req)
		if resp.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid limit %q status = %d", raw, resp.Code)
		}
	}
	req = httptest.NewRequest(http.MethodGet, "/audit?action=site.create&limit=1", nil)
	resp = httptest.NewRecorder()
	logger.Events(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("action filter status = %d", resp.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/audit?limit=1", nil)
	resp = httptest.NewRecorder()
	logger.Events(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("rolling limit status = %d", resp.Code)
	}
}

func TestAppendRefusesSameSizeTamperedMiddleAuditEvent(t *testing.T) {
	logger, _ := newTestLogger(t)
	ctx := context.Background()
	for _, action := range []string{"site.create", "site.update", "site.delete"} {
		if err := logger.LogAs(ctx, "admin", action, "site-a", "record"); err != nil {
			t.Fatal(err)
		}
	}

	before, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatalf("valid initial chain: %v", err)
	}
	mutated := bytes.Replace(before, []byte(`"action":"site.update"`), []byte(`"action":"site.updatf"`), 1)
	if len(mutated) != len(before) || bytes.Equal(mutated, before) {
		t.Fatal("test mutation did not change exactly one byte while preserving file size")
	}
	if err := os.WriteFile(logger.path, mutated, 0600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(logger.path, future, future); err != nil {
		t.Fatal(err)
	}

	if err := logger.LogAs(ctx, "admin", "site.restore", "site-a", "must be refused"); err == nil {
		t.Fatal("append succeeded after same-size middle-record tampering")
	}
	after, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, mutated) {
		t.Fatal("tampered audit history was modified by a subsequent append")
	}
	if err := logger.Verify(logger.path); err == nil {
		t.Fatal("full verification accepted the tampered chain")
	}
}

func TestAppendPeriodicallyVerifiesSameSizeSameMtimeAuditTampering(t *testing.T) {
	logger, _ := newTestLogger(t)
	ctx := context.Background()
	for _, action := range []string{"site.create", "site.update", "site.delete"} {
		if err := logger.LogAs(ctx, "admin", action, "site-a", "record"); err != nil {
			t.Fatal(err)
		}
	}

	statePath := logger.path + ".state"
	s, err := logger.loadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	s.LastFullVerifyTimeNS = time.Now().Add(-fullAuditVerifyInterval - time.Second).UnixNano()
	if err := logger.writeState(statePath, s); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	mutated := bytes.Replace(before, []byte(`"action":"site.update"`), []byte(`"action":"site.updatf"`), 1)
	if len(mutated) != len(before) || bytes.Equal(mutated, before) {
		t.Fatal("test mutation did not change exactly one byte while preserving file size")
	}
	if err := os.WriteFile(logger.path, mutated, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(logger.path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	unchanged, err := os.Stat(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Size() != info.Size() || !unchanged.ModTime().Equal(info.ModTime()) {
		t.Fatalf("test did not preserve checkpoint metadata: before=(%d, %s) after=(%d, %s)", info.Size(), info.ModTime(), unchanged.Size(), unchanged.ModTime())
	}

	if err := logger.LogAs(ctx, "admin", "site.restore", "site-a", "must be refused"); err == nil {
		t.Fatal("periodic full verification did not reject same-size, same-mtime tampering")
	}
	after, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, mutated) {
		t.Fatal("tampered audit history was modified by a subsequent append")
	}
}

func TestFullAuditVerificationRunsAfterClockMovesBackward(t *testing.T) {
	now := time.Date(2026, time.November, 20, 10, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name             string
		lastVerified     time.Time
		wantVerification bool
	}{
		{name: "fresh checkpoint", lastVerified: now.Add(-time.Minute), wantVerification: false},
		{name: "expired checkpoint", lastVerified: now.Add(-fullAuditVerifyInterval), wantVerification: true},
		{name: "clock moved behind checkpoint", lastVerified: now.Add(time.Minute), wantVerification: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := fullAuditVerificationDue(test.lastVerified.UnixNano(), now)
			if got != test.wantVerification {
				t.Fatalf("fullAuditVerificationDue() = %t, want %t", got, test.wantVerification)
			}
		})
	}
}

func TestReadScopedEventsFiltersTenantTargetsAndActor(t *testing.T) {
	logger, _ := newTestLogger(t)
	ctx := context.Background()
	for _, event := range []struct{ actor, action, target string }{
		{"admin", "site.deploy", "alice-site"},
		{"admin", "site.deploy", "bob-site"},
		{"alice", "auth.login.succeeded", "login"},
		{"bob", "auth.login.succeeded", "login"},
	} {
		if err := logger.LogAs(ctx, event.actor, event.action, event.target, "detail"); err != nil {
			t.Fatal(err)
		}
	}
	events, err := ReadScopedEvents(logger.path, []string{"alice", "alice-site"}, "alice", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Target != "alice-site" || events[1].Actor != "alice" {
		t.Fatalf("scoped events = %#v", events)
	}
}

func TestReadScopedEventsRejectsLimitsAndHandlesMissingLogs(t *testing.T) {
	for _, limit := range []int{0, 501} {
		if _, err := ReadScopedEvents("", nil, "", limit); err == nil {
			t.Fatalf("invalid limit %d was accepted", limit)
		}
	}
	if events, err := ReadScopedEvents("", nil, "", 10); err != nil || len(events) != 0 {
		t.Fatalf("unconfigured audit log = %#v, %v", events, err)
	}
	missing := filepath.Join(t.TempDir(), "missing.jsonl")
	if events, err := ReadScopedEvents(missing, nil, "", 10); err != nil || len(events) != 0 {
		t.Fatalf("missing audit log = %#v, %v", events, err)
	}

	logger, _ := newTestLogger(t)
	for _, target := range []string{"site-a", "site-b", "site-c"} {
		if err := logger.LogAs(context.Background(), "admin", "site.update", target, "updated"); err != nil {
			t.Fatal(err)
		}
	}
	events, err := ReadScopedEvents(logger.path, []string{"site-a", "site-b", "site-c"}, "", 1)
	if err != nil || len(events) != 1 || events[0].Target != "site-c" {
		t.Fatalf("scoped rolling limit = %#v, %v", events, err)
	}
}

func TestAuditHTTPHandlersReportConfiguredMissingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-yet-created.jsonl")
	logger := &defaultLogger{path: path}
	response := httptest.NewRecorder()
	logger.Events(response, httptest.NewRequest(http.MethodGet, "/audit", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"integrity":"empty"`) {
		t.Fatalf("missing-log events response = %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	logger.SecurityChecks(response, httptest.NewRequest(http.MethodGet, "/security-checks", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"integrity":"empty"`) {
		t.Fatalf("missing-log security response = %d %s", response.Code, response.Body.String())
	}
}

func TestLoggerRejectsTamperedLogAndMissingIdentity(t *testing.T) {
	logger, _ := newTestLogger(t)
	if err := logger.LogAs(context.Background(), "admin", "site.create", "site-a", "created"); err != nil {
		t.Fatal(err)
	}
	if err := logger.LogAs(context.Background(), "", "site.update", "site-a", "bad"); err == nil {
		t.Fatal("missing actor was accepted")
	}
	data, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logger.path, append(data, []byte(`{"broken":true}`+"\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err == nil {
		t.Fatal("tampered audit log verified")
	}
	req := httptest.NewRequest(http.MethodGet, "/audit", nil)
	resp := httptest.NewRecorder()
	logger.Events(resp, req)
	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("tampered events status = %d", resp.Code)
	}
}

func TestAuditClassificationAndHandlerLevels(t *testing.T) {
	if got := MUST_AUDIT.String(); got != "MUST_AUDIT" {
		t.Fatalf("MUST_AUDIT string = %q", got)
	}
	if got := BEST_EFFORT.String(); got != "BEST_EFFORT" {
		t.Fatalf("BEST_EFFORT string = %q", got)
	}
	if got := AuditLevel(99).String(); got != "UNKNOWN" {
		t.Fatalf("unknown level string = %q", got)
	}
	if GetClassification("site.delete") == nil || GetClassification("unknown") != nil {
		t.Fatal("audit classifications are incorrect")
	}
	var messages []string
	handler := NewDefaultAuditHandler(func(_ AuditLevel, message string) { messages = append(messages, message) })
	if err := handler.Audit(SHOULD_AUDIT, "site.create", "admin", "site-a", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := handler.AuditOrFail(MUST_AUDIT, "site.delete", "admin", "site-a", "ok"); err == nil {
		t.Fatal("MUST_AUDIT unexpectedly succeeded")
	}
	if err := handler.AuditOrFail(SHOULD_AUDIT, "site.create", "admin", "site-a", "ok"); err != nil {
		t.Fatal("SHOULD_AUDIT unexpectedly failed: ", err)
	}
	if err := handler.AuditWithResult(MUST_AUDIT, "site.delete", "admin", "site-a", "failed", os.ErrPermission); err == nil {
		t.Fatal("failed MUST_AUDIT unexpectedly succeeded")
	}
	if err := handler.AuditWithResult(SHOULD_AUDIT, "site.create", "admin", "site-a", "failed", os.ErrPermission); err != nil {
		t.Fatal("failed SHOULD_AUDIT unexpectedly failed: ", err)
	}
	if err := handler.AuditWithResult(MUST_AUDIT, "site.delete", "admin", "site-a", "ok", nil); err != nil {
		t.Fatal("successful MUST_AUDIT unexpectedly failed: ", err)
	}
	if len(messages) != 6 {
		t.Fatalf("handler messages = %d", len(messages))
	}
}

func signedTestEvent(t *testing.T, sequence uint64, previous string) Event {
	t.Helper()
	event := Event{
		Time:         "2026-01-01T00:00:00Z",
		Sequence:     sequence,
		Actor:        "admin",
		Action:       "site.update",
		Target:       "site-a",
		Detail:       "test",
		PreviousHash: previous,
	}
	var err error
	event.Hash, err = hashEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func writeTestEvents(t *testing.T, path string, events ...Event) {
	t.Helper()
	data := make([]byte, 0)
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileTailRecoveryAndCorruptionBranches(t *testing.T) {
	logger, _ := newTestLogger(t)
	first := signedTestEvent(t, 1, "")
	second := signedTestEvent(t, 2, first.Hash)
	base := state{Version: 1, Sequence: 1, Hash: first.Hash, FirstSequence: 1}
	originalPath := logger.path

	t.Run("missing log", func(t *testing.T) {
		os.Remove(logger.path)
		got, err := logger.reconcileTail(base)
		if err != nil || got.FirstSequence != 2 || got.FirstPreviousHash != first.Hash {
			t.Fatalf("missing log recovery = %#v, %v", got, err)
		}
	})
	t.Run("empty log", func(t *testing.T) {
		if err := os.WriteFile(logger.path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := logger.reconcileTail(base)
		if err != nil || got.FirstSequence != 2 {
			t.Fatalf("empty log recovery = %#v, %v", got, err)
		}
	})
	t.Run("directory scanner error", func(t *testing.T) {
		directory := filepath.Join(t.TempDir(), "audit-dir")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		logger.path = directory
		if _, err := logger.reconcileTail(base); err == nil {
			t.Fatal("directory scanner error was ignored")
		}
		logger.path = originalPath
	})
	t.Run("open error", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "file-parent")
		if err := os.WriteFile(parent, nil, 0600); err != nil {
			t.Fatal(err)
		}
		logger.path = filepath.Join(parent, "audit.jsonl")
		if _, err := logger.reconcileTail(base); err == nil {
			t.Fatal("audit open error was ignored")
		}
		logger.path = originalPath
	})
	t.Run("committed tail", func(t *testing.T) {
		writeTestEvents(t, logger.path, first)
		got, err := logger.reconcileTail(base)
		if err != nil || got.Sequence != base.Sequence {
			t.Fatalf("committed tail = %#v, %v", got, err)
		}
	})
	t.Run("uncommitted tail", func(t *testing.T) {
		writeTestEvents(t, logger.path, first, second)
		got, err := logger.reconcileTail(base)
		if err != nil || got.Sequence != 2 || got.Hash != second.Hash {
			t.Fatalf("uncommitted tail = %#v, %v", got, err)
		}
	})

	invalidCases := []struct {
		name  string
		data  []byte
		state state
	}{
		{name: "malformed event", data: []byte("not-json\n"), state: base},
		{name: "invalid event", data: []byte(`{"sequence":0}` + "\n"), state: base},
		{name: "prefix mismatch", state: state{Version: 1, Sequence: 1, Hash: first.Hash, FirstSequence: 9}},
		{name: "tail mismatch", state: state{Version: 1, Sequence: 1, Hash: strings.Repeat("0", 64), FirstSequence: 1}},
		{name: "inconsistent chain", state: state{Version: 1, Sequence: 9, Hash: first.Hash, FirstSequence: 1}},
	}
	for _, test := range invalidCases {
		t.Run(test.name, func(t *testing.T) {
			if test.data == nil {
				writeTestEvents(t, logger.path, first)
			} else if err := os.WriteFile(logger.path, test.data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := logger.reconcileTail(test.state); err == nil {
				t.Fatal("corrupt chain was accepted")
			}
		})
	}

	badSignature := second
	badSignature.Hash = strings.Repeat("f", 64)
	writeTestEvents(t, logger.path, first, badSignature)
	if _, err := logger.reconcileTail(base); err == nil {
		t.Fatal("invalid uncommitted signature was accepted")
	}
	badCommitted := first
	badCommitted.Hash = strings.Repeat("f", 64)
	writeTestEvents(t, logger.path, badCommitted)
	if _, err := logger.reconcileTail(base); err == nil {
		t.Fatal("invalid committed signature was accepted")
	}
}

func TestAuditChainStateValidationBranches(t *testing.T) {
	logger, root := newTestLogger(t)
	missing := filepath.Join(root, "missing.state")
	if got, err := logger.loadState(missing); err != nil || got.Version != 0 {
		t.Fatalf("missing state = %#v, %v", got, err)
	}
	statePath := logger.path + ".state"
	keyCheck, err := auditKeyCheck()
	if err != nil {
		t.Fatal(err)
	}
	valid := state{Version: 1, Sequence: 1, Hash: strings.Repeat("a", 64), FirstSequence: 1, KeyCheck: keyCheck}
	if err := logger.writeState(statePath, valid); err != nil {
		t.Fatal(err)
	}
	if got, err := logger.loadState(statePath); err != nil || got.Sequence != 1 {
		t.Fatalf("valid state = %#v, %v", got, err)
	}

	variants := []struct {
		name string
		edit func(*state)
	}{
		{name: "malformed", edit: nil},
		{name: "version", edit: func(s *state) { s.Version = 2 }},
		{name: "hash with zero sequence", edit: func(s *state) { s.Sequence = 0 }},
		{name: "short hash", edit: func(s *state) { s.Hash = "short" }},
		{name: "first sequence", edit: func(s *state) { s.FirstSequence = 3 }},
		{name: "key check", edit: func(s *state) { s.KeyCheck = "wrong" }},
		{name: "signature", edit: func(s *state) { s.Signature = "wrong" }},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			if variant.edit == nil {
				if err := os.WriteFile(statePath, []byte("not-json"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				candidate := valid
				variant.edit(&candidate)
				data, err := json.Marshal(candidate)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := logger.loadState(statePath); err == nil {
				t.Fatal("invalid state was accepted")
			}
		})
	}

	if err := logger.writeState(filepath.Join(root, "missing", "state"), valid); err == nil {
		t.Fatal("writeState succeeded in a missing directory")
	}
	if err := os.Mkdir(filepath.Join(root, "state-directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.loadState(filepath.Join(root, "state-directory")); err == nil {
		t.Fatal("loadState accepted a directory")
	}
	previousKeyPath := auditKeyPath
	if err := logger.writeState(statePath, valid); err != nil {
		t.Fatal(err)
	}
	TestSetKeyPath(filepath.Join(root, "missing-key"))
	t.Setenv("STEPANEL_AUDIT_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	if _, err := logger.loadState(statePath); err == nil {
		t.Fatal("loadState succeeded without a signing key")
	}
	TestSetKeyPath(previousKeyPath)
}

func TestAuditStateCacheHintPreservesLegacySignatureCompatibility(t *testing.T) {
	logger, root := newTestLogger(t)
	keyCheck, err := auditKeyCheck()
	if err != nil {
		t.Fatal(err)
	}
	stateWithCache := state{
		Version:                1,
		Sequence:               1,
		Hash:                   strings.Repeat("a", 64),
		FirstSequence:          1,
		KeyCheck:               keyCheck,
		LastValidatedSize:      123,
		LastValidatedModTimeNS: time.Now().UnixNano(),
		LastFullVerifyTimeNS:   time.Now().UnixNano(),
	}
	if err := logger.writeState(filepath.Join(root, "cached.state"), stateWithCache); err != nil {
		t.Fatal(err)
	}
	loadedCached, err := logger.loadState(filepath.Join(root, "cached.state"))
	if err != nil {
		t.Fatal(err)
	}
	if loadedCached.LastValidatedSize != stateWithCache.LastValidatedSize || loadedCached.CacheSignature == "" {
		t.Fatalf("valid cache hint was not loaded: %#v", loadedCached)
	}

	legacyEquivalent := stateWithCache
	legacyEquivalent.LastValidatedSize = 0
	legacyEquivalent.CacheSignature = ""
	got, err := signState(stateWithCache)
	if err != nil {
		t.Fatal(err)
	}
	want, err := signState(legacyEquivalent)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("cache hint changed the legacy state signature")
	}

	data, err := os.ReadFile(filepath.Join(root, "cached.state"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted state
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	persisted.CacheSignature = "tampered"
	data, err = json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "tampered.state")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := logger.loadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LastValidatedSize != 0 || loaded.CacheSignature != "" {
		t.Fatalf("tampered cache hint was trusted: %#v", loaded)
	}

	corruptLogger, _ := newTestLogger(t)
	if err := corruptLogger.Log(context.Background(), "first", "site", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptLogger.path, []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := corruptLogger.Log(context.Background(), "second", "site", "must fail"); err == nil {
		t.Fatal("audit append ignored a corrupted log")
	}

	TestSetKeyPath(filepath.Join(root, "missing-cache-key"))
	t.Setenv("STEPANEL_AUDIT_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	if _, err := signCacheState(stateWithCache); err == nil {
		t.Fatal("cache signature succeeded without a signing key")
	}
	if _, err := signState(stateWithCache); err == nil {
		t.Fatal("state signature succeeded without a signing key")
	}
}

func TestAuditUtilityValidationAndFallbacks(t *testing.T) {
	if err := New("   ").(*defaultLogger).Log(context.Background(), "ignored", "ignored", "ignored"); err != nil {
		t.Fatal("whitespace audit path was not treated as unconfigured: ", err)
	}
	if got := truncateValue("abcdef", 3); got != "abc" {
		t.Fatalf("truncateValue = %q", got)
	}
	if got := truncateValue("héllo", 3); got != "hél" {
		t.Fatalf("unicode truncateValue = %q", got)
	}
	if err := validateEvent(Event{}); err == nil {
		t.Fatal("empty event was accepted")
	}
	if err := validateEvent(Event{Sequence: 1, Actor: "admin", Action: "read", Time: "bad"}); err == nil {
		t.Fatal("invalid timestamp was accepted")
	}
	if err := validateEvent(Event{Sequence: 1, Actor: "admin", Action: "read", Time: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}

	logger, _ := newTestLogger(t)
	if err := logger.Log(context.Background(), "site.read", "site-a", "ok"); err != nil {
		t.Fatal(err)
	}
	if logger.PersistenceError() != nil {
		t.Fatal("successful log recorded a persistence error")
	}
	t.Setenv("STEPANEL_AUDIT_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", strings.Repeat("s", 32))
	previousKeyPath := auditKeyPath
	TestSetKeyPath(filepath.Join(t.TempDir(), "missing-key"))
	t.Cleanup(func() { TestSetKeyPath(previousKeyPath) })
	if _, err := auditSigningKey(); err == nil {
		t.Fatal("session secret was accepted as the audit signing key")
	}
	t.Setenv("STEPANEL_SESSION_SECRET", "short")
	if _, err := auditSigningKey(); err == nil {
		t.Fatal("short audit key was accepted")
	}
	if _, err := hashEvent(Event{Sequence: 1}); err == nil {
		t.Fatal("hashEvent succeeded without a signing key")
	}
	if _, err := signState(state{Version: 1}); err == nil {
		t.Fatal("signState succeeded without a signing key")
	}
}

func TestVerifyAndRetentionFailures(t *testing.T) {
	logger, _ := newTestLogger(t)
	if err := logger.Verify(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing audit log verified")
	}
	if err := logger.Verify(t.TempDir()); err == nil {
		t.Fatal("directory audit log verified")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(empty); err == nil {
		t.Fatal("empty audit log verified")
	}
	if err := logger.Log(context.Background(), "site.read", "site-a", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatal(err)
	}
	statePath := logger.path + ".state"
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err == nil {
		t.Fatal("audit log without chain state verified")
	}
	verifiedLogger, _ := newTestLogger(t)
	if err := verifiedLogger.Log(context.Background(), "site.read", "site-a", "verified"); err != nil {
		t.Fatal(err)
	}
	verifiedStatePath := verifiedLogger.path + ".state"
	verifiedState, err := verifiedLogger.loadState(verifiedStatePath)
	if err != nil {
		t.Fatal(err)
	}
	verifiedState.Sequence = 99
	verifiedState.Signature, err = signState(verifiedState)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifiedLogger.writeState(verifiedStatePath, verifiedState); err != nil {
		t.Fatal(err)
	}
	if err := verifiedLogger.Verify(verifiedLogger.path); err == nil {
		t.Fatal("chain state tail mismatch was accepted")
	}
	verifiedState, err = verifiedLogger.loadState(verifiedStatePath)
	if err != nil {
		t.Fatal(err)
	}
	verifiedState.Sequence = 1
	verifiedState.FirstSequence = 2
	verifiedState.Signature, err = signState(verifiedState)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifiedLogger.writeState(verifiedStatePath, verifiedState); err != nil {
		t.Fatal(err)
	}
	if err := verifiedLogger.Verify(verifiedLogger.path); err == nil {
		t.Fatal("chain state prefix mismatch was accepted")
	}
	for name, events := range map[string][]Event{
		"chain break": {
			signedTestEvent(t, 1, ""),
			signedTestEvent(t, 3, "wrong-previous"),
		},
		"invalid event": {{Sequence: 0, Actor: "admin", Action: "read", Time: "2026-01-01T00:00:00Z"}},
	} {
		path := filepath.Join(t.TempDir(), name+".log")
		writeTestEvents(t, path, events...)
		if err := logger.Verify(path); err == nil {
			t.Fatalf("%s unexpectedly verified", name)
		}
	}
	badSignature := signedTestEvent(t, 1, "")
	badSignature.Hash = strings.Repeat("0", 64)
	badPath := filepath.Join(t.TempDir(), "bad-signature.log")
	writeTestEvents(t, badPath, badSignature)
	if err := logger.Verify(badPath); err == nil {
		t.Fatal("invalid event signature verified")
	}

	retained := filepath.Join(t.TempDir(), "retained.log")
	retainedLogger := New(retained).(*defaultLogger)
	if err := os.WriteFile(retained, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(retained, maxAuditLogBytes); err != nil {
		t.Fatal(err)
	}
	if err := retainedLogger.Log(context.Background(), "site.read", "site-a", "too large"); err == nil {
		t.Fatal("oversized audit log accepted")
	}
}

func TestAuditAppendFailureBoundaries(t *testing.T) {
	logger, root := newTestLogger(t)
	parent := filepath.Join(root, "lock-parent")
	if err := os.WriteFile(parent, nil, 0600); err != nil {
		t.Fatal(err)
	}
	originalPath := logger.path
	logger.path = filepath.Join(parent, "audit.jsonl")
	if _, _, err := logger.acquireLock(); err == nil {
		t.Fatal("audit lock parent failure was ignored")
	}
	logger.path = originalPath
	if err := os.WriteFile(logger.path+".state", []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := logger.Log(context.Background(), "site.read", "site-a", "state failure"); err == nil {
		t.Fatal("invalid audit state was ignored")
	}
	if err := os.Remove(logger.path + ".state"); err != nil {
		t.Fatal(err)
	}
	if err := logger.LogAs(context.Background(), "", "site.read", "site-a", "bad actor"); err == nil {
		t.Fatal("missing actor was accepted")
	}
	if err := logger.LogAs(context.Background(), "admin", "", "site-a", "bad action"); err == nil {
		t.Fatal("missing action was accepted")
	}
}

func TestAuditAppendRejectsUnavailableSigningKey(t *testing.T) {
	logger, _ := newTestLogger(t)
	previousKeyPath := auditKeyPath
	TestSetKeyPath(filepath.Join(t.TempDir(), "missing-key"))
	t.Setenv("STEPANEL_AUDIT_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	t.Cleanup(func() { TestSetKeyPath(previousKeyPath) })
	if err := logger.Log(context.Background(), "site.read", "site-a", "missing key"); err == nil {
		t.Fatal("audit append succeeded without a signing key")
	}
}

func TestAuditAppendFilesystemFailureBranches(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*defaultLogger) error
		inject func()
	}{
		{name: "mkdir", inject: func() { auditMkdirAll = func(string, os.FileMode) error { return errors.New("mkdir") } }},
		{name: "stat", inject: func() { auditStat = func(string) (os.FileInfo, error) { return nil, errors.New("stat") } }},
		{name: "open file", inject: func() {
			auditOpenFile = func(string, int, os.FileMode) (*os.File, error) { return nil, errors.New("open") }
		}},
		{name: "write", inject: func() { auditWrite = func(*os.File, []byte) (int, error) { return 0, errors.New("write") } }},
		{name: "short write", inject: func() { auditWrite = func(_ *os.File, data []byte) (int, error) { return len(data) - 1, nil } }},
		{name: "sync", inject: func() { auditSync = func(*os.File) error { return errors.New("sync") } }},
		{name: "close", inject: func() { auditClose = func(*os.File) error { return errors.New("close") } }},
		{name: "directory open", inject: func() { auditOpen = func(string) (*os.File, error) { return nil, errors.New("directory open") } }},
		{name: "legacy rename", setup: func(logger *defaultLogger) error { return os.WriteFile(logger.path, []byte("legacy\n"), 0600) }, inject: func() { auditRename = func(string, string) error { return errors.New("rename") } }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			logger, _ := newTestLogger(t)
			preserveAuditHooks(t)
			if test.setup != nil {
				if err := test.setup(logger); err != nil {
					t.Fatal(err)
				}
			}
			test.inject()
			if err := logger.Log(context.Background(), "site.read", "site-a", "failure"); err == nil {
				t.Fatal("filesystem failure was ignored")
			}
		})
	}
	t.Run("lock error through append", func(t *testing.T) {
		logger, root := newTestLogger(t)
		parent := filepath.Join(root, "lock-parent")
		if err := os.WriteFile(parent, nil, 0600); err != nil {
			t.Fatal(err)
		}
		logger.path = filepath.Join(parent, "audit.jsonl")
		if err := logger.Log(context.Background(), "site.read", "site-a", "lock"); err == nil {
			t.Fatal("append ignored lock acquisition failure")
		}
	})
}

func TestAuditEventsEmptyAndReadFailures(t *testing.T) {
	missing := New(filepath.Join(t.TempDir(), "missing.jsonl")).(*defaultLogger)
	request := httptest.NewRequest(http.MethodGet, "/audit", nil)
	response := httptest.NewRecorder()
	missing.Events(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"integrity":"empty"`) {
		t.Fatalf("missing audit events = %d %s", response.Code, response.Body.String())
	}

	emptyPath := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	empty := New(emptyPath).(*defaultLogger)
	response = httptest.NewRecorder()
	empty.Events(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty audit events status = %d", response.Code)
	}

	directory := New(t.TempDir()).(*defaultLogger)
	response = httptest.NewRecorder()
	directory.Events(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("directory audit events status = %d", response.Code)
	}
}

func TestReadVerifiedEventsRejectsEveryIntegrityFailure(t *testing.T) {
	logger, root := newTestLogger(t)
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("missing audit log was accepted")
	}
	malformedPath := filepath.Join(root, "malformed-read.jsonl")
	if err := os.WriteFile(malformedPath, []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	logger.path = malformedPath
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("malformed audit log was accepted")
	}
	emptyPath := filepath.Join(root, "empty-read.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	logger.path = emptyPath
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("empty audit log was accepted")
	}

	first := signedTestEvent(t, 1, "")
	second := signedTestEvent(t, 2, first.Hash)
	writeTestEvents(t, emptyPath, first, second)
	// A valid log without its signed state must fail closed.
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("audit log without state was accepted")
	}

	badSignature := second
	badSignature.Hash = strings.Repeat("0", 64)
	writeTestEvents(t, emptyPath, first, badSignature)
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("invalid event signature was accepted")
	}
	broken := signedTestEvent(t, 4, "wrong")
	writeTestEvents(t, emptyPath, first, broken)
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("broken event chain was accepted")
	}
	writeTestEvents(t, emptyPath, first, second)
	keyCheck, err := auditKeyCheck()
	if err != nil {
		t.Fatal(err)
	}
	chainState := state{Version: 1, Sequence: 2, Hash: second.Hash, FirstSequence: 1, KeyCheck: keyCheck}
	if err := logger.writeState(emptyPath+".state", chainState); err != nil {
		t.Fatal(err)
	}
	chainState.Sequence = 9
	chainState.Signature, err = signState(chainState)
	if err != nil {
		t.Fatal(err)
	}
	if err := logger.writeState(emptyPath+".state", chainState); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil {
		t.Fatal("chain state mismatch was accepted")
	}
}

func preserveAuditHooks(t *testing.T) {
	t.Helper()
	mkdirAll, stat, createTemp, rename, open, openFile := auditMkdirAll, auditStat, auditCreateTemp, auditRename, auditOpen, auditOpenFile
	chmod, write, syncFile, closeFile := auditChmod, auditWrite, auditSync, auditClose
	sleep, tries := auditLockSleep, auditLockTries
	t.Cleanup(func() {
		auditMkdirAll, auditStat, auditCreateTemp, auditRename, auditOpen, auditOpenFile = mkdirAll, stat, createTemp, rename, open, openFile
		auditChmod, auditWrite, auditSync, auditClose = chmod, write, syncFile, closeFile
		auditLockSleep, auditLockTries = sleep, tries
	})
}

func TestAuditReadersWaitForAppendLock(t *testing.T) {
	logger, _ := newTestLogger(t)
	if err := logger.Log(context.Background(), "site.read", "site-a", "ok"); err != nil {
		t.Fatal(err)
	}
	_, unlock, err := logger.acquireLock()
	if err != nil {
		t.Fatal(err)
	}
	oldTries, oldSleep := auditLockTries, auditLockSleep
	auditLockTries = 1
	auditLockSleep = func(time.Duration) {}
	t.Cleanup(func() {
		auditLockTries, auditLockSleep = oldTries, oldSleep
	})
	if err := logger.Verify(logger.path); err == nil || !strings.Contains(err.Error(), "timeout acquiring audit lock") {
		t.Fatalf("Verify while append lock is held = %v, want lock timeout", err)
	}
	if _, err := logger.readVerifiedEvents("", "", 10); err == nil || !strings.Contains(err.Error(), "timeout acquiring audit lock") {
		t.Fatalf("readVerifiedEvents while append lock is held = %v, want lock timeout", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatalf("Verify after releasing append lock: %v", err)
	}
}

func TestAuditVerifyReportsLockReleaseFailure(t *testing.T) {
	logger, _ := newTestLogger(t)
	if err := logger.Log(context.Background(), "site.read", "site-a", "ok"); err != nil {
		t.Fatal(err)
	}
	originalClose := auditClose
	auditClose = func(file *os.File) error {
		_ = file.Close()
		return errors.New("injected lock close failure")
	}
	t.Cleanup(func() { auditClose = originalClose })
	if err := logger.Verify(logger.path); err == nil || !strings.Contains(err.Error(), "release audit lock") {
		t.Fatalf("Verify() error = %v, want lock release failure", err)
	}
}

func TestAuditStateWriteAndLockFailureBranches(t *testing.T) {
	logger, root := newTestLogger(t)
	keyCheck, err := auditKeyCheck()
	if err != nil {
		t.Fatal(err)
	}
	stateValue := state{Version: 1, Sequence: 1, Hash: strings.Repeat("a", 64), FirstSequence: 1, KeyCheck: keyCheck}
	tests := []struct {
		name   string
		inject func()
	}{
		{name: "create temp", inject: func() { auditCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("create") } }},
		{name: "chmod", inject: func() { auditChmod = func(*os.File, os.FileMode) error { return errors.New("chmod") } }},
		{name: "write", inject: func() { auditWrite = func(*os.File, []byte) (int, error) { return 0, errors.New("write") } }},
		{name: "short write", inject: func() { auditWrite = func(_ *os.File, data []byte) (int, error) { return len(data) - 1, nil } }},
		{name: "file sync", inject: func() { auditSync = func(*os.File) error { return errors.New("sync") } }},
		{name: "file close", inject: func() { auditClose = func(*os.File) error { return errors.New("close") } }},
		{name: "rename", inject: func() { auditRename = func(string, string) error { return errors.New("rename") } }},
		{name: "directory open", inject: func() { auditOpen = func(string) (*os.File, error) { return nil, errors.New("open") } }},
		{name: "directory sync", inject: func() {
			calls := 0
			auditSync = func(*os.File) error {
				calls++
				if calls == 2 {
					return errors.New("directory sync")
				}
				return nil
			}
		}},
		{name: "directory close", inject: func() {
			calls := 0
			auditClose = func(*os.File) error {
				calls++
				if calls == 2 {
					return errors.New("directory close")
				}
				return nil
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			preserveAuditHooks(t)
			test.inject()
			if err := logger.writeState(filepath.Join(root, test.name+"-state"), stateValue); err == nil {
				t.Fatal("writeState unexpectedly succeeded")
			}
		})
	}

	lockPath := logger.path + ".lock"
	if err := os.WriteFile(lockPath, []byte("held"), 0600); err != nil {
		t.Fatal(err)
	}
	preserveAuditHooks(t)
	auditLockTries = 1
	auditLockSleep = func(time.Duration) {}
	if _, _, err := logger.acquireLock(); err == nil {
		t.Fatal("audit lock timeout was not reported")
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
}

func TestAuditReclaimsLockOwnedByDeadProcess(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	if err := os.WriteFile(lockPath, []byte("999999 1"), 0600); err != nil {
		t.Fatal(err)
	}

	lock, unlock, err := logger.acquireLock()
	if err != nil {
		t.Fatalf("stale audit lock was not reclaimed: %v", err)
	}
	if lock != lockPath {
		t.Fatalf("lock path = %q, want %q", lock, lockPath)
	}
	if err := unlock(); err != nil {
		t.Fatalf("release reclaimed audit lock: %v", err)
	}
}

func TestAuditReclaimsStaleEmptyLock(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	if err := os.WriteFile(lockPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-2 * emptyAuditLockStaleAfter)
	if err := os.Chtimes(lockPath, stale, stale); err != nil {
		t.Fatal(err)
	}
	if !reclaimStaleLock(lockPath) {
		t.Fatal("stale empty lock was not reclaimed")
	}
}

func TestAuditDoesNotReclaimFreshEmptyLock(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	if err := os.WriteFile(lockPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if reclaimStaleLock(lockPath) {
		t.Fatal("fresh empty lock was reclaimed during its publication grace period")
	}
}

func TestAuditLockPublishesCompleteOwnerMetadata(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatalf("create audit lock: %v", err)
	}
	contents, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(string(contents)); len(fields) < 2 {
		t.Fatalf("published audit lock metadata = %q, want pid and process start time", contents)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(lockPath), ".audit-lock-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary audit lock files remain: %v", leftovers)
	}
	if err := unlock(); err != nil {
		t.Fatalf("release audit lock: %v", err)
	}
}

func TestCreateAuditLockRejectsMissingDirectory(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "missing", "audit.lock")
	if unlock, err := createAuditLock(lockPath); err == nil {
		if unlock != nil {
			_ = unlock()
		}
		t.Fatal("created audit lock when its parent directory did not exist")
	}
}

func TestCreateAuditLockDoesNotReplaceExistingLock(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "audit.lock")
	want := []byte("existing owner")
	if err := os.WriteFile(lockPath, want, 0600); err != nil {
		t.Fatal(err)
	}
	if unlock, err := createAuditLock(lockPath); err == nil {
		if unlock != nil {
			_ = unlock()
		}
		t.Fatal("created audit lock over an existing owner's lock")
	}
	got, err := os.ReadFile(lockPath)
	if err != nil || string(got) != string(want) {
		t.Fatalf("existing lock changed: data=%q err=%v", got, err)
	}
}

func TestCreateAuditLockSyncFailureDoesNotPublish(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "audit.lock")
	originalSync := auditSync
	auditSync = func(*os.File) error { return errors.New("injected sync failure") }
	t.Cleanup(func() { auditSync = originalSync })
	if _, err := createAuditLock(lockPath); err == nil || !strings.Contains(err.Error(), "sync audit lock metadata") {
		t.Fatalf("createAuditLock error = %v, want metadata sync failure", err)
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed lock was published: stat err=%v", err)
	}
}

func TestCreateAuditLockWriteFailuresDoNotPublish(t *testing.T) {
	for _, test := range []struct {
		name  string
		write func(*os.File, []byte) (int, error)
	}{
		{name: "write error", write: func(*os.File, []byte) (int, error) { return 0, errors.New("injected write failure") }},
		{name: "short write", write: func(_ *os.File, data []byte) (int, error) { return len(data) - 1, nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			lockPath := filepath.Join(root, "audit.lock")
			originalWrite := auditLockWrite
			auditLockWrite = test.write
			t.Cleanup(func() { auditLockWrite = originalWrite })
			if _, err := createAuditLock(lockPath); err == nil || !strings.Contains(err.Error(), "write audit lock metadata") {
				t.Fatalf("createAuditLock error = %v, want metadata write failure", err)
			}
			if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed lock was published: stat err=%v", err)
			}
		})
	}
}

func TestAuditLockReleaseReportsCloseFailure(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "audit.lock")
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	originalClose := auditClose
	auditClose = func(file *os.File) error {
		_ = file.Close()
		return errors.New("injected close failure")
	}
	t.Cleanup(func() { auditClose = originalClose })
	if err := unlock(); err == nil || !strings.Contains(err.Error(), "injected close failure") {
		t.Fatalf("unlock error = %v, want file close failure", err)
	}
	if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock remains after release: stat err=%v", err)
	}
}

func TestAuditLockReleasePreservesReplacement(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	want := []byte("replacement owner")
	if err := os.WriteFile(lockPath, want, 0600); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatalf("release replaced lock: %v", err)
	}
	got, err := os.ReadFile(lockPath)
	if err != nil || string(got) != string(want) {
		t.Fatalf("replacement lock changed: data=%q err=%v", got, err)
	}
}

func TestAuditReclaimsLockFromPreviousBoot(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	start := processStartTime(os.Getpid())
	if start == 0 {
		t.Fatal("could not read current process start time")
	}
	contents := fmt.Sprintf("%d %d previous-boot-id", os.Getpid(), start)
	if err := os.WriteFile(lockPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if !reclaimStaleLock(lockPath) {
		t.Fatal("lock from a previous boot was not reclaimed")
	}
}

func TestAuditKeepsLiveLockWhenBootIDIsUnavailable(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	start := processStartTime(os.Getpid())
	if start == 0 {
		t.Fatal("could not read current process start time")
	}
	original := kernelBootID
	kernelBootID = func() string { return "" }
	t.Cleanup(func() { kernelBootID = original })
	contents := fmt.Sprintf("%d %d some-boot-id", os.Getpid(), start)
	if err := os.WriteFile(lockPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if reclaimStaleLock(lockPath) {
		t.Fatal("a live owner's lock was reclaimed because the boot ID was unreadable")
	}
}

func TestReadBootID(t *testing.T) {
	if got := readBootID(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Fatalf("missing boot ID file returned %q, want empty", got)
	}
	path := filepath.Join(t.TempDir(), "boot_id")
	if err := os.WriteFile(path, []byte("abc-123\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readBootID(path); got != "abc-123" {
		t.Fatalf("readBootID = %q, want abc-123", got)
	}
}

func TestAuditLockOwnerValidationRejectsMalformedAndLiveOwners(t *testing.T) {
	if processStartTime(0) != 0 || processStartTime(-1) != 0 {
		t.Fatal("nonpositive process IDs must not have a start time")
	}
	if processStartTime(2147483647) != 0 {
		t.Fatal("nonexistent process unexpectedly had a start time")
	}
	start := processStartTime(os.Getpid())
	if start == 0 {
		t.Fatal("could not read current process start time")
	}
	root := t.TempDir()
	for i, contents := range []string{"", "123", "bad 1", "-1 1", "123 nope", "123 0", fmt.Sprintf("%d %d", os.Getpid(), start)} {
		path := filepath.Join(root, fmt.Sprintf("lock-%d", i))
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if reclaimStaleLock(path) {
			t.Fatalf("reclaimed malformed or live lock %q", contents)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("retained lock %q is missing: %v", contents, err)
		}
	}
}

func TestAuditDoesNotReclaimLockWhenOwnerInspectionIsUnavailable(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "audit.lock")
	start := processStartTime(os.Getpid())
	if start == 0 {
		t.Fatal("could not read current process start time")
	}
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%d %d", os.Getpid(), start)), 0600); err != nil {
		t.Fatal(err)
	}
	original := auditProcessStartTime
	auditProcessStartTime = func(int) uint64 { return 0 }
	t.Cleanup(func() { auditProcessStartTime = original })
	if reclaimStaleLock(path) {
		t.Fatal("reclaimed a lock when owner liveness could not be inspected")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock was removed after unknown owner inspection: %v", err)
	}
}

func TestAuditCrossProcessWritersSerializeChain(t *testing.T) {
	logger, root := newTestLogger(t)
	const processes = 8
	const writesPerProcess = 4
	commands := make([]*exec.Cmd, 0, processes)
	outputs := make([]*bytes.Buffer, 0, processes)
	gate := filepath.Join(root, "start-writers")
	for i := 0; i < processes; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAuditCrossProcessWriter$")
		cmd.Env = append(os.Environ(),
			"STEPANEL_AUDIT_TEST_WRITER=1",
			"STEPANEL_AUDIT_TEST_LOG="+logger.path,
			"STEPANEL_AUDIT_TEST_KEY="+filepath.Join(root, "audit.key"),
			"STEPANEL_AUDIT_TEST_GATE="+gate,
			fmt.Sprintf("STEPANEL_AUDIT_TEST_WRITES=%d", writesPerProcess),
		)
		output := &bytes.Buffer{}
		cmd.Stdout = output
		cmd.Stderr = output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, cmd)
		outputs = append(outputs, output)
	}
	if err := os.WriteFile(gate, []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("cross-process audit writer failed: %v\n%s", err, outputs[i].String())
		}
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatalf("cross-process audit chain failed verification: %v", err)
	}
	data, err := os.ReadFile(logger.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		t.Fatal("cross-process audit log is empty")
	}
	if got, want := len(strings.Split(strings.TrimSpace(string(data)), "\n")), processes*writesPerProcess; got != want {
		t.Fatalf("cross-process event count = %d, want %d", got, want)
	}
}

func TestAuditCrossProcessWriter(t *testing.T) {
	if os.Getenv("STEPANEL_AUDIT_TEST_WRITER") != "1" {
		return
	}
	TestSetKeyPath(os.Getenv("STEPANEL_AUDIT_TEST_KEY"))
	logger := New(os.Getenv("STEPANEL_AUDIT_TEST_LOG"))
	writes, err := strconv.Atoi(os.Getenv("STEPANEL_AUDIT_TEST_WRITES"))
	if err != nil {
		t.Fatal(err)
	}
	gate := os.Getenv("STEPANEL_AUDIT_TEST_GATE")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(gate); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for concurrent writer start gate")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < writes; i++ {
		if err := logger.Log(context.Background(), "cross-process", "writer", fmt.Sprintf("%d", i)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReconcileTailInitializesMissingPrefixFromFirstEvent(t *testing.T) {
	logger, _ := newTestLogger(t)
	first := signedTestEvent(t, 1, "")
	writeTestEvents(t, logger.path, first)
	got, err := logger.reconcileTail(state{Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstSequence != first.Sequence || got.FirstPreviousHash != first.PreviousHash {
		t.Fatalf("initialized audit prefix = %#v", got)
	}
}

func TestReconcileTailFailsClosedWhenSigningKeyIsUnavailable(t *testing.T) {
	logger, root := newTestLogger(t)
	first := signedTestEvent(t, 1, "")
	writeTestEvents(t, logger.path, first)
	previousKeyPath := auditKeyPath
	auditKeyPath = filepath.Join(root, "missing.key")
	t.Cleanup(func() { auditKeyPath = previousKeyPath })
	_, err := logger.reconcileTail(state{Version: 1, Sequence: first.Sequence, Hash: first.Hash, FirstSequence: first.Sequence})
	if err == nil {
		t.Fatal("reconciliation accepted an unverifiable tail without a signing key")
	}
}

func TestAuditReadHandlersRejectInvalidStateFile(t *testing.T) {
	logger, _ := newTestLogger(t)
	if err := logger.LogAs(context.Background(), "admin", "site.update", "site-a", "updated"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logger.path+".state", []byte("not a signed state"), 0600); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	logger.Events(response, httptest.NewRequest(http.MethodGet, "/audit", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("invalid state events status = %d body=%s", response.Code, response.Body.String())
	}
	if _, err := ReadScopedEvents(logger.path, []string{"site-a"}, "admin", 10); err == nil {
		t.Fatal("scoped reader accepted an invalid chain state")
	}
}

func TestAuditLegacyLogIsPreservedBeforeStartingChain(t *testing.T) {
	logger, root := newTestLogger(t)
	if err := os.WriteFile(logger.path, []byte("legacy audit data\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := logger.Log(context.Background(), "site.read", "site-a", "new chain"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	foundLegacy := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "audit.jsonl.legacy-") {
			foundLegacy = true
			break
		}
	}
	if !foundLegacy {
		t.Fatal("legacy audit log was not preserved")
	}
}

func TestAuditStaleLockReclaimPreservesReplacementLock(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	if err := os.WriteFile(lockPath, []byte("999999999 1"), 0600); err != nil {
		t.Fatal(err)
	}
	judged, err := os.Lstat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	// Another waiter reclaims the same stale lock and publishes its own live
	// lock before this waiter removes what it judged stale.
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if removeLockIfUnchanged(lockPath, judged) {
		t.Fatal("stale-lock reclaim removed a replacement live lock")
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("replacement lock missing: %v", err)
	}
}

func TestAuditDoesNotReclaimNonRegularLock(t *testing.T) {
	logger, _ := newTestLogger(t)
	lockPath := logger.path + ".lock"
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("999999999 1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}
	if reclaimStaleLock(lockPath) {
		t.Fatal("reclaimed a symlinked audit lock")
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("symlinked lock removed: %v", err)
	}
}

func TestAuditLockReleaseToleratesMissingLock(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "audit.lock")
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatalf("release of an already-removed lock: %v", err)
	}
}

func TestAuditLockReleaseReportsOwnerStatFailure(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "audit.lock")
	unlock, err := createAuditLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	// The owner descriptor is closed after the first release, so a repeated
	// release cannot prove inode identity and must not touch the path.
	if err := os.WriteFile(lockPath, []byte("other owner"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err == nil {
		t.Fatal("repeated release succeeded without a verifiable owner")
	}
	if _, err := os.Lstat(lockPath); err != nil {
		t.Fatalf("repeated release removed another owner's lock: %v", err)
	}
}

func TestPersistenceErrorRecoversButHealthKeepsFailureHistory(t *testing.T) {
	logger, _ := newTestLogger(t)
	previousDefault := defaultAudit
	SetDefault(logger)
	t.Cleanup(func() { SetDefault(previousDefault) })
	ctx := context.Background()
	previousMkdirAll := auditMkdirAll
	t.Cleanup(func() { auditMkdirAll = previousMkdirAll })

	ioErr := errors.New("filesystem unavailable")
	auditMkdirAll = func(string, os.FileMode) error { return ioErr }
	for i := 0; i < 2; i++ {
		if err := logger.LogAs(ctx, "admin", "site.read", "site-a", "x"); !errors.Is(err, ioErr) {
			t.Fatalf("append %d error = %v", i, err)
		}
	}
	if !errors.Is(logger.PersistenceError(), ioErr) {
		t.Fatalf("PersistenceError() = %v, want %v", logger.PersistenceError(), ioErr)
	}
	failed := CurrentHealth()
	if failed.FailureCount != 2 || failed.LastFailure.IsZero() || !failed.LastSuccess.IsZero() {
		t.Fatalf("health after failures = %+v", failed)
	}

	auditMkdirAll = previousMkdirAll
	if err := logger.LogAs(ctx, "admin", "site.read", "site-a", "x"); err != nil {
		t.Fatal(err)
	}
	if err := logger.PersistenceError(); err != nil {
		t.Fatalf("PersistenceError() after recovery = %v", err)
	}
	recovered := CurrentHealth()
	if recovered.Writes != 3 || recovered.WriteTime <= 0 {
		t.Fatalf("write accounting after recovery = %+v", recovered)
	}
	if recovered.LastError != nil || recovered.FailureCount != 2 || !recovered.LastFailure.Equal(failed.LastFailure) || recovered.LastSuccess.IsZero() {
		t.Fatalf("health after recovery = %+v", recovered)
	}
	if err := logger.Verify(logger.path); err != nil {
		t.Fatalf("chain after recovered failures: %v", err)
	}
}
