package stepanel

import (
	"errors"
	"os"
	"strings"
)

const visitorConfirmationProcessStateFile = "visitor-confirmation-process-state"

// visitorConfirmationProcessState distinguishes a graceful process stop from
// a crash. If the panel exits while a visitor-confirmation withdrawal exists
// only in memory, the next process invalidates prior confirmations even when
// the spool is readable but contains no record.
type visitorConfirmationProcessState struct {
	path string
}

func newVisitorConfirmationProcessState(recoveryRoot string) (*visitorConfirmationProcessState, error) {
	path, err := safePath(recoveryRoot, visitorConfirmationProcessStateFile)
	if err != nil {
		return nil, err
	}
	return &visitorConfirmationProcessState{path: path}, nil
}

// begin returns true only when the previous process recorded a clean stop,
// then durably marks this process as running before it accepts observations.
// A missing, malformed, or unclean state requires conservative invalidation.
func (s *visitorConfirmationProcessState) begin() (bool, error) {
	previous, err := os.ReadFile(s.path)
	clean := err == nil && strings.TrimSpace(string(previous)) == "clean"
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := writeAtomic(s.path, []byte("running\n"), 0600); err != nil {
		return false, err
	}
	return clean, nil
}

func (s *visitorConfirmationProcessState) finishClean() error {
	return writeAtomic(s.path, []byte("clean\n"), 0600)
}

func (a *App) hasUndurableVisitorWithdrawal() bool {
	a.visitorPending.mu.Lock()
	defer a.visitorPending.mu.Unlock()
	for _, pending := range a.visitorPending.pending {
		if pending != nil && !pending.durable {
			return true
		}
	}
	return false
}
