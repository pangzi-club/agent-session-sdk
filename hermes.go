package agentsession

// hermes.go aligns with src/main/agents/hermes.ts:
// the sessions table in ~/.hermes/state.db (hidden / archived rows are filtered out).
// Most sessions are not tied to a filesystem workspace (feishu / cron / desktop sources),
// so workspace groups them under the `Hermes | <source>` pseudo path.
// Hermes creates state.db with its first persisted session, so an installed
// store without it simply has no sessions; any other open failure is an error.

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ScanHermes aligns with scanHermes.
func ScanHermes(agentDir string) ([]SessionInfo, error) {
	db, dbPath, err := openHermesState(agentDir)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return []SessionInfo{}, nil
	}
	defer db.Close()
	rows, err := QueryMaps(db, "SELECT * FROM sessions")
	if err != nil {
		return nil, err
	}
	out := []SessionInfo{}
	for _, row := range rows {
		if isHermesFlagOn(row["hidden"]) || isHermesFlagOn(row["archived"]) {
			continue
		}
		id := AsString(row["id"])
		if id == nil || *id == "" {
			continue
		}
		createdAt := FirstOr(0.0, SecToMs(row["started_at"]))
		out = append(out, SessionInfo{
			ID:        *id,
			Workspace: hermesWorkspace(row),
			Title:     ToTitle(AsString(row["title"])),
			CreatedAt: createdAt,
			UpdatedAt: FirstOr(createdAt, SecToMs(row["last_activity_at"])),
			SizeBytes: 0,
			FilePath:  strPtr(dbPath + "#" + *id),
		})
	}
	return out, nil
}

// openHermesState opens Hermes' session database and returns a nil db when
// the store has none yet. Hermes creates state.db with its first persisted
// session, so an installed store without it has no sessions: an empty store,
// not a broken one. A store path that is not a directory (Windows reports a
// file-as-directory miss as not-exist too) and any other open failure come
// back as errors.
func openHermesState(agentDir string) (*sql.DB, string, error) {
	dbPath := filepath.Join(agentDir, "state.db")
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		if info, dirErr := os.Lstat(agentDir); dirErr == nil && info.IsDir() {
			return nil, dbPath, nil
		}
		return nil, dbPath, err
	}
	db, err := OpenSQLite(dbPath)
	return db, dbPath, err
}

// hermesWorkspace aligns with hermes.ts: cwd wins; otherwise group by source
// (source missing too, fall back to "Hermes").
func hermesWorkspace(row map[string]any) string {
	if cwd := AsString(row["cwd"]); cwd != nil && *cwd != "" {
		return *cwd
	}
	if source := AsString(row["source"]); source != nil && *source != "" {
		return fmt.Sprintf("Hermes | %s", *source)
	}
	return "Hermes"
}

// isHermesFlagOn aligns with the hidden !== 1 && !== true filter in hermes.ts
// (node:sqlite returns INTEGER as the number 1).
func isHermesFlagOn(v any) bool {
	if AsBoolTrue(v) {
		return true
	}
	if f, ok := AsNumber(v); ok && f == 1 {
		return true
	}
	return false
}
