package agentsession

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Hermes creates state.db with its first persisted session. An installed
// store without it has no sessions and must scan empty rather than fail, so
// an installed-but-unused Hermes does not turn every full scan into a failure.
// An absent store stays absent; a store path that is a regular file is still
// a broken store.
func TestScanHermesTreatsMissingStateDBAsEmpty(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, ".hermes")
	writeFile(t, filepath.Join(store, "config.yaml"), "model: test\n")

	if sessions, err := ScanHermes(store); err != nil || len(sessions) != 0 {
		t.Fatalf("sessions without state.db = %+v, err = %v, want none", sessions, err)
	}
	if report := ScanSessionsDetailed(home); len(agentFailures(report.Failures, "hermes")) != 0 {
		t.Fatalf("installed Hermes without state.db produced failures: %+v", report.Failures)
	}
	if report := ScanAllUsageDetailed(home); len(agentFailures(report.Failures, "hermes")) != 0 {
		t.Fatalf("usage scan produced Hermes failures: %+v", report.Failures)
	}

	if _, err := ScanHermes(filepath.Join(home, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent store error = %v, want os.ErrNotExist", err)
	}

	broken := t.TempDir()
	writeFile(t, filepath.Join(broken, ".hermes"), "not a directory")
	if report := ScanSessionsDetailed(broken); len(agentFailures(report.Failures, "hermes")) != 1 {
		t.Fatalf("failures for a file store = %+v, want one Hermes failure", report.Failures)
	}
}

func agentFailures(failures []AgentScanFailure, agentID string) []AgentScanFailure {
	out := []AgentScanFailure{}
	for _, failure := range failures {
		if failure.AgentID == agentID {
			out = append(out, failure)
		}
	}
	return out
}
