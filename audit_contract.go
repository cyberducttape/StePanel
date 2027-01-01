package stepanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/cyberducttape/StePanel/internal/audit"
)

// Audit contract. Every audit call site uses exactly one of two classes; see
// docs/AUDIT_CONTRACT.md for the classification of operations.
//
// Class A — security ledger events (BeginSecurityAudit, SecurityAuditRequired).
// For high-impact operations: deleting sites or databases, credential and
// key changes, deployments and restores, suspensions, privilege and API-token
// changes. The operation must not mutate anything unless its intent has been
// durably recorded:
//
//	intent  := BeginSecurityAudit(...)   // refuse the request if this fails
//	mutation
//	intent.Completed(...) / intent.Failed(...)
//
// Once the intent is durable, terminal audit failures are returned to the
// caller and leave a durable pending-operation row. Operators can reconcile
// that row through the administrator endpoint; reconciliation never replays
// the underlying mutation. Publication failures after a durable outbox commit
// are retried separately and do not change the mutation result.
//
// Revocations are the one Class A exception to intent-first ordering.
// Operations that only remove access (revoking API tokens or sessions,
// suspending an account) must never be blocked by an unavailable audit sink:
// an outage, or an attacker who fills the disk, must not be able to stop an
// administrator from cutting off a compromised account. They run first and
// are then recorded with RevocationAudit, which records durably and logs a
// critical error if it cannot. Restoring access (unsuspending) is a grant
// and uses BeginSecurityAudit.
//
// Class B — telemetry (TelemetryAudit). Informational events such as logins,
// reconciliations and failures of background work. Best effort: a failure is
// logged and never affects the operation.
//
// "Durably recorded" means persisted in the SQLite audit outbox, or, where no
// outbox is configured (CLI subcommands and tests), appended to the signed
// audit log. Publication from the outbox to the signed log is retried by the
// outbox; it is not part of the durability decision.

// errSecurityAuditUnavailable reports that a Class A event was not recorded.
var errSecurityAuditUnavailable = errors.New("security audit ledger is unavailable")

// SecurityAuditRequired durably records one Class A event. A non-nil error
// means the event was not recorded; when called before a mutation, the caller
// must refuse the operation.
func SecurityAuditRequired(auditLog, actor, action, target, detail string) error {
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(action) == "" {
		return errors.New("audit actor and action are required")
	}
	if defaultAuditOutbox != nil {
		return defaultAuditOutbox.recordDurably(context.Background(), auditLog, actor, action, target, detail)
	}
	return publishAuditEvent(auditLog, actor, action, target, detail)
}

// SecurityAudit is a durably recorded Class A intent awaiting its outcome.
type SecurityAudit struct {
	auditLog, actor, action, target string
	operationID                     string
	recorded                        bool
}

// BeginSecurityAudit durably records "<action>.initiated" before a Class A
// mutation. If it returns an error, nothing may be changed; handlers should
// respond with refuseWithoutSecurityAudit.
func BeginSecurityAudit(auditLog, actor, action, target, detail string) (*SecurityAudit, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, fmt.Errorf("create security audit operation ID: %w", err)
	}
	id := hex.EncodeToString(idBytes[:])
	var err error
	if defaultAuditOutbox != nil {
		err = defaultAuditOutbox.beginSecurityAudit(context.Background(), auditLog, id, actor, action, target, detail)
	} else {
		err = SecurityAuditRequired(auditLog, actor, action+".initiated", target, securityAuditOperationDetail(id, detail))
	}
	if err != nil {
		log.Printf("[CRITICAL] refusing %s for %s/%s: %v", action, actor, target, err)
		return nil, errors.Join(errSecurityAuditUnavailable, err)
	}
	return &SecurityAudit{auditLog: auditLog, actor: actor, action: action, target: target, operationID: id}, nil
}

// Completed records the successful outcome as "<action>".
func (s *SecurityAudit) Completed(detail string) error {
	return s.outcome(s.action, detail)
}

// Failed records the failed outcome as "<action>.failed".
func (s *SecurityAudit) Failed(detail string) error {
	return s.outcome(s.action+".failed", detail)
}

// Finish records Completed(*outcome) if *outcome is non-empty and Failed
// otherwise. Handlers with many exit paths defer it and set the outcome at
// the point where the change takes effect. It does nothing if the handler has
// already recorded a more specific outcome with Completed or Failed.
func (s *SecurityAudit) Finish(outcome *string, failure string) error {
	if s != nil && s.recorded {
		return nil
	}
	if *outcome != "" {
		return s.Completed(*outcome)
	}
	return s.Failed(failure)
}

func (s *SecurityAudit) outcome(action, detail string) error {
	if s == nil {
		return errors.New("missing security audit intent")
	}
	var err error
	if defaultAuditOutbox != nil {
		err = defaultAuditOutbox.completeSecurityAudit(context.Background(), s.auditLog, s.operationID, s.actor, s.action, action, s.target, detail)
	} else {
		err = SecurityAuditRequired(s.auditLog, s.actor, action, s.target, securityAuditOperationDetail(s.operationID, detail))
	}
	if err != nil {
		log.Printf("[CRITICAL] security audit outcome %s for %s/%s was not recorded (intent is on record): %v", action, s.actor, s.target, err)
		defaultAuditOutbox.recordOutcomeFailure(s.operationID)
		return err
	}
	s.recorded = true
	return nil
}

func securityAuditOperationDetail(id, detail string) string {
	if detail == "" {
		return "operation_id=" + id
	}
	return "operation_id=" + id + "; " + detail
}

// RevocationAudit records a completed access revocation as a Class A ledger
// event. It never blocks or fails the revocation; if the event cannot be
// recorded durably, the failure is logged as critical.
func RevocationAudit(auditLog, actor, action, target, detail string) {
	if err := SecurityAuditRequired(auditLog, actor, action, target, detail); err != nil {
		log.Printf("[CRITICAL] revocation %s for %s/%s was applied but not recorded: %v", action, actor, target, err)
	}
}

// refuseWithoutSecurityAudit answers a request whose Class A intent could
// not be recorded. Nothing was changed.
func refuseWithoutSecurityAudit(w http.ResponseWriter) {
	writeSiteOperationError(w, nil, errAuditRefusal)
}

// errAuditRefusal is the service-level form of
// refuseWithoutSecurityAudit, for operations shared with durable workers.
var errAuditRefusal = operationFailure(http.StatusServiceUnavailable, "audit persistence is unavailable; the operation was not performed")

// TelemetryAudit records a Class B event. It never fails the caller; an
// unhealthy audit sink is logged rather than hidden.
func TelemetryAudit(auditLog, actor, action, target, detail string) {
	if defaultAuditOutbox != nil {
		if err := defaultAuditOutbox.enqueue(context.Background(), auditLog, actor, action, target, detail); err != nil {
			log.Printf("[ERROR] audit outbox unavailable for %s/%s: %v", action, target, err)
		}
		return
	}
	if err := publishAuditEvent(auditLog, actor, action, target, detail); err != nil {
		log.Printf("[ERROR] telemetry audit failed for %s/%s: %v", action, target, err)
	}
}

// publishAuditEvent appends one event to the signed audit log. It is the
// single writer used by the outbox and by processes without an outbox.
func publishAuditEvent(auditLog, actor, action, target, detail string) error {
	// Sync root package's mocked auditKeyPath to audit package for tests
	if auditKeyPath != "/etc/stepanel-audit.key" {
		audit.TestSetKeyPath(auditKeyPath)
	}
	return audit.New(auditLog).LogAs(context.Background(), actor, action, target, detail)
}
