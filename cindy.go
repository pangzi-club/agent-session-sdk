package agentsession

// cindy.go reads Cindy's local profile database and its Pi, Codex or Claude Code
// session transcripts. Sessions are stored in <store>/cindy-<dataOwnerId>.db,
// while visible turns live in the transcript file recorded by sdk_session_id.
// The owner directory is keyed by the first 20 hex characters of
// SHA-256(dataOwnerId), so selecting the newest profile database and its
// matching owner directory preserves Cindy's account boundary.
//
// Cindy ships in two editions with separate Electron userData directories: the
// global build namespaces itself as CindyGlobal, while the CN build
// (com.xd.cindycn) keeps Electron's default, the app name Cindy. The registry
// scans both stores and merges their sessions, so switching editions or
// keeping both installed never hides either history.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// cindyStoreNames lists the userData directory names of the Cindy editions in
// scan order. The global build is the original store; the CN build uses the
// plain app name.
func cindyStoreNames() []string {
	return []string{"CindyGlobal", "Cindy"}
}

// cindyStoreDirectories returns every store directory relative to home, one
// per edition, following Electron's appData convention for the platform.
func cindyStoreDirectories(goos string) []string {
	var root string
	switch goos {
	case "windows":
		root = `AppData/Roaming`
	case "linux":
		root = `.config`
	default:
		root = `Library/Application Support`
	}
	directories := make([]string, 0, len(cindyStoreNames()))
	for _, name := range cindyStoreNames() {
		directories = append(directories, root+"/"+name)
	}
	return directories
}

// cindyStoreDirectory returns the primary store directory relative to home.
func cindyStoreDirectory(goos string) string {
	return cindyStoreDirectories(goos)[0]
}

// cindyWindowsAppData returns the redirected APPDATA root when it is absolute.
// Every edition's store then lives directly under it.
func cindyWindowsAppData() string {
	if appData := os.Getenv("APPDATA"); filepath.IsAbs(appData) {
		return appData
	}
	return ""
}

func sameCindyWindowsPath(path, absolutePath string) bool {
	path, err := filepath.Abs(path)
	return err == nil && strings.EqualFold(path, filepath.Clean(absolutePath))
}

func cindyHomeForStore(agentDir string) string {
	if runtime.GOOS == "windows" {
		if appData := cindyWindowsAppData(); appData != "" {
			for _, name := range cindyStoreNames() {
				if sameCindyWindowsPath(agentDir, filepath.Join(appData, name)) {
					if home, err := os.UserHomeDir(); err == nil {
						return home
					}
				}
			}
		}
	}
	home := agentDir
	for range strings.Split(cindyStoreDirectory(runtime.GOOS), "/") {
		home = filepath.Dir(home)
	}
	return home
}

func ScanCindy(agentDir string) ([]SessionInfo, error) {
	database, ownerDir, err := activeCindyProfileE(agentDir)
	if err != nil {
		return nil, err
	}
	if database == "" || ownerDir == "" {
		return []SessionInfo{}, nil
	}

	db, err := OpenSQLite(database)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := QueryMaps(db, "SELECT * FROM sessions ORDER BY updated_at DESC")
	if err != nil {
		return nil, err
	}
	messageSizes := cindyMessageSizes(db)

	out := []SessionInfo{}
	for _, row := range rows {
		if isCindyHidden(row) {
			continue
		}
		id := AsString(row["id"])
		workspace := AsString(row["working_dir"])
		if id == nil || *id == "" || workspace == nil || *workspace == "" {
			continue
		}

		createdAt := FirstOr(0.0, AsEpochMs(row["created_at"]))
		updatedAt := FirstOr(createdAt, AsEpochMs(row["updated_at"]))
		file, err := cindyTranscriptE(agentDir, workspace, AsString(row["agent_kind"]), row["sdk_session_id"])
		if err != nil {
			return nil, err
		}
		format := cindyTranscriptFormat(FirstOr("", AsString(row["agent_kind"])), FirstOr("", AsString(row["sdk_session_id"])))
		sizeBytes := FileSize(file)
		if sizeBytes == 0 && messageSizes[*id] > 0 {
			// The engine transcript never reached this machine: the session ran
			// on another device (remote agent) or under a different home. Cindy
			// mirrors every visible turn in the profile database, so the mirror
			// stands in for the missing file as a "<db>#<session-id>" reference.
			file = database + "#" + *id
			format = "cindy-db"
			sizeBytes = messageSizes[*id]
		}
		// A session with no transcript file and no mirrored messages was
		// created but never messaged; consumers mark it blank instead of
		// reporting a read error when it is opened.
		var blank *bool
		if file == "" && messageSizes[*id] == 0 {
			value := true
			blank = &value
		}
		out = append(out, SessionInfo{
			transcriptFormat: format,
			ID:               *id,
			Workspace:        *workspace,
			Title:            ToTitle(row["title"]),
			Blank:            blank,
			CreatedAt:        createdAt,
			UpdatedAt:        updatedAt,
			SizeBytes:        sizeBytes,
			FilePath:         filePathOrNil(file),
		})
	}
	return out, nil
}

// cindyMessageSizes measures each session's mirrored messages. Remote-agent
// sessions never write an engine transcript locally, but every visible turn
// is mirrored in the messages table, so its size stands in for the file size.
// A missing or older messages table returns nil: those profiles keep the
// metadata-only behavior.
func cindyMessageSizes(db *sql.DB) map[string]float64 {
	rows, err := QueryMaps(db, `SELECT session_id,
		SUM(LENGTH(COALESCE(content, '')) + LENGTH(COALESCE(agent_meta, ''))) AS size_bytes
		FROM messages WHERE rewind_at IS NULL GROUP BY session_id`)
	if err != nil {
		return nil
	}
	sizes := make(map[string]float64, len(rows))
	for _, row := range rows {
		id := AsString(row["session_id"])
		size, ok := AsNumber(row["size_bytes"])
		if id == nil || !ok {
			continue
		}
		sizes[*id] = size
	}
	return sizes
}

// activeCindyProfile picks the profile database touched most recently. Cindy
// owns one database per dataOwnerId and the matching owner directory proves
// that the profile's local namespace exists on this machine.
func activeCindyProfile(agentDir string) (string, string) {
	database, ownerDir, _ := activeCindyProfileE(agentDir)
	return database, ownerDir
}

func activeCindyProfileE(agentDir string) (string, string, error) {
	databases, err := ListFilesE(agentDir, ".db", false)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var database string
	var databaseActivity time.Time
	for _, candidate := range databases {
		if !strings.HasPrefix(filepath.Base(candidate), "cindy-") {
			continue
		}
		info, err := os.Stat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		activity := cindyProfileActivity(candidate, info)
		if database == "" || activity.After(databaseActivity) {
			database = candidate
			databaseActivity = activity
		}
	}
	if database == "" {
		return "", "", nil
	}

	dataOwnerID := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(database), ".db"), "cindy-")
	if dataOwnerID == "" {
		return "", "", nil
	}
	ownerDir := filepath.Join(agentDir, "owners", cindyOwnerDirName(dataOwnerID))
	info, err := os.Stat(ownerDir)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", nil
	}
	return database, ownerDir, nil
}

// Cindy may leave recent session metadata in WAL before a checkpoint, so
// profile activity includes the database and its WAL timestamps.
func cindyProfileActivity(database string, info os.FileInfo) time.Time {
	activity := info.ModTime()
	if wal, err := os.Stat(database + "-wal"); err == nil && wal.ModTime().After(activity) {
		return wal.ModTime()
	}
	return activity
}

func cindyOwnerDirName(dataOwnerID string) string {
	sum := sha256.Sum256([]byte(dataOwnerID))
	return hex.EncodeToString(sum[:])[:20]
}

func isCindyHidden(row map[string]any) bool {
	if row["hidden_at"] != nil {
		return true
	}
	if status := AsString(row["status"]); status != nil {
		return *status == "deleted" || *status == "hidden"
	}
	return false
}

func cindyTranscriptE(agentDir string, workspace, agentKind *string, value any) (string, error) {
	file := AsString(value)
	if file == nil || *file == "" {
		return "", nil
	}
	if agentKind == nil || cindyStoredPathIsAbsolute(*file) {
		return *file, nil
	}
	switch *agentKind {
	case "codex":
		return cindyCodexTranscriptE(agentDir, *file)
	case "cc":
		return cindyClaudeTranscriptE(agentDir, workspace, *file)
	}
	return *file, nil
}

func cindyTranscriptFormat(agentKind, file string) string {
	if cindyStoredPathIsAbsolute(file) {
		return "pi"
	}
	switch agentKind {
	case "cc":
		return "claude"
	case "codex":
		return "codex"
	case "pi":
		return "pi"
	default:
		return ""
	}
}

// cindyStoredPathIsAbsolute reports whether a stored sdk_session_id is an
// absolute transcript path rather than an engine-native session ID. Legacy
// rows store POSIX paths, which filepath.IsAbs rejects on Windows, so a
// leading slash counts on every platform.
func cindyStoredPathIsAbsolute(file string) bool {
	return filepath.IsAbs(file) || strings.HasPrefix(file, "/")
}

// cindyClaudeTranscript follows Cindy's Claude config candidates. The current
// CLI writes to CLAUDE_CONFIG_DIR or ~/.claude; claude-home is the legacy dev
// fallback. A session may move with its workspace, so a direct miss is followed
// by a filename lookup.
func cindyClaudeTranscript(agentDir string, workspace *string, sessionID string) string {
	file, _ := cindyClaudeTranscriptE(agentDir, workspace, sessionID)
	return file
}

func cindyClaudeTranscriptE(agentDir string, workspace *string, sessionID string) (string, error) {
	if workspace == nil || *workspace == "" || sessionID == "" {
		return "", nil
	}
	home := cindyHomeForStore(agentDir)
	configDirs := []string{}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		configDirs = append(configDirs, dir)
	}
	configDirs = append(configDirs, filepath.Join(home, ".claude"), filepath.Join(agentDir, "claude-home"))
	for _, configDir := range configDirs {
		root := filepath.Join(configDir, "projects")
		file := filepath.Join(root, cindyClaudeProjectKey(*workspace), sessionID+".jsonl")
		if regularFile(file) {
			return file, nil
		}
		candidates, err := ListFilesE(root, ".jsonl", true)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		for _, candidate := range candidates {
			if filepath.Base(candidate) == sessionID+".jsonl" {
				return candidate, nil
			}
		}
	}
	return "", nil
}

func cindyClaudeProjectKey(workspace string) string {
	var key strings.Builder
	for _, r := range filepath.ToSlash(workspace) {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			key.WriteRune(r)
		} else {
			key.WriteByte('-')
		}
	}
	value := key.String()
	if len(value) > 200 {
		value = value[:200]
	}
	return value
}

func regularFile(file string) bool {
	info, err := os.Stat(file)
	return err == nil && info.Mode().IsRegular()
}

// cindyClaudeSessionClaims lists the Claude-native session ids that Cindy's
// Claude engine wrote into the shared ~/.claude store: the sdk_session_id of
// every cc row, across both editions and every profile under home. Claude
// Code's readers skip these ids, so such a session is listed and counted
// under Cindy alone. Hidden rows keep claiming their transcript (a session
// Cindy hides must not resurface as Claude Code's), while a legacy row that
// stores a transcript path is read as Pi here and claims nothing. A profile
// that cannot be read contributes no claims instead of failing the Claude
// scan, which then lists those sessions as before.
func cindyClaudeSessionClaims(home string) map[string]bool {
	claims := map[string]bool{}
	for _, relative := range cindyStoreDirectories(runtime.GOOS) {
		store := resolveAgentStore(home, "cindy", relative)
		databases, err := ListFilesE(store, ".db", false)
		if err != nil {
			continue
		}
		for _, database := range databases {
			if !strings.HasPrefix(filepath.Base(database), "cindy-") {
				continue
			}
			for _, row := range cindyClaudeRows(database) {
				id := AsString(row["sdk_session_id"])
				if id == nil || *id == "" || cindyStoredPathIsAbsolute(*id) {
					continue
				}
				claims[*id] = true
			}
		}
	}
	return claims
}

// cindyClaudeRows reads the Claude session ids one profile database claims.
// A database that cannot be read or queried is unknown here, not empty for
// good: the caller simply keeps the claims of the other profiles.
func cindyClaudeRows(database string) []map[string]any {
	db, err := OpenSQLite(database)
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := QueryMaps(db, "SELECT sdk_session_id FROM sessions WHERE agent_kind = 'cc' AND sdk_session_id IS NOT NULL")
	if err != nil {
		return nil
	}
	return rows
}

// cindyClaudeClaimsSignature hashes the claimed ids. Claude's indexed rows
// depend on them, so folding the hash into Claude's store signature rebuilds
// those rows when a claim changes without a change under ~/.claude (Cindy
// importing an existing Claude Code session), while Cindy's other activity
// leaves Claude's rows alone.
func cindyClaudeClaimsSignature(home string) string {
	claims := cindyClaudeSessionClaims(home)
	ids := make([]string, 0, len(claims))
	for id := range claims {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return Sha256Hex(strings.Join(ids, "\x00"))
}

// cindyCodexTranscript maps a stored Codex session ID onto the rollout file in
// Cindy's embedded Codex home. Existing profiles store absolute Pi paths, so
// the recursive lookup only runs for newer Codex-backed sessions.
func cindyCodexTranscript(agentDir, sessionID string) string {
	file, _ := cindyCodexTranscriptE(agentDir, sessionID)
	return file
}

func cindyCodexTranscriptE(agentDir, sessionID string) (string, error) {
	if sessionID == "" {
		return "", nil
	}
	files, err := ListFilesE(filepath.Join(agentDir, "codex-home", "sessions"), ".jsonl", true)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if strings.HasSuffix(filepath.Base(file), sessionID+".jsonl") {
			return file, nil
		}
	}
	return "", nil
}

func filePathOrNil(file string) *string {
	if file == "" {
		return nil
	}
	return &file
}
