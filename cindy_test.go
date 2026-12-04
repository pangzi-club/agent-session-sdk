package agentsession

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The store directories follow Electron's appData convention per platform and
// cover every Cindy edition: the global build names its userData directory
// CindyGlobal, while the CN build keeps the app name Cindy. Windows is where
// the previous macOS-only path made Cindy invisible.
func TestCindyStoreDirectory(t *testing.T) {
	want := map[string][]string{
		"windows": {`AppData/Roaming/CindyGlobal`, `AppData/Roaming/Cindy`},
		"linux":   {`.config/CindyGlobal`, `.config/Cindy`},
		"darwin":  {`Library/Application Support/CindyGlobal`, `Library/Application Support/Cindy`},
	}
	for goos, directories := range want {
		if got := cindyStoreDirectories(goos); !slices.Equal(got, directories) {
			t.Fatalf("%s store dirs = %q, want %q", goos, got, directories)
		}
		if got := cindyStoreDirectory(goos); got != directories[0] {
			t.Fatalf("%s primary store dir = %q, want %q", goos, got, directories[0])
		}
	}
	def := agentDefByID("cindy")
	if cindyStoreDirectory(runtime.GOOS) != def.directory {
		t.Fatalf("registry cindy directory %q does not match cindyStoreDirectory", def.directory)
	}
	if extras := def.extraDirectories; !slices.Equal(extras, cindyStoreDirectories(runtime.GOOS)[1:]) {
		t.Fatalf("registry cindy extra directories %q do not match cindyStoreDirectories", extras)
	}
}

// Legacy rows store POSIX transcript paths; on Windows filepath.IsAbs is
// false for them, yet they must still be treated as paths, not session ids.
func TestCindyStoredPathIsAbsolute(t *testing.T) {
	posixPath := `/Users/demo/Library/Application Support/CindyGlobal/pi-agent-home/sessions/s.jsonl`
	if !cindyStoredPathIsAbsolute(posixPath) {
		t.Errorf("stored POSIX path %q not detected as absolute", posixPath)
	}
	windowsPath := `C:\Users\demo\AppData\Roaming\CindyGlobal\pi-agent-home\sessions\s.jsonl`
	if got, want := cindyStoredPathIsAbsolute(windowsPath), runtime.GOOS == "windows"; got != want {
		t.Errorf("stored Windows path %q absolute on %s = %t, want %t", windowsPath, runtime.GOOS, got, want)
	}
	for _, id := range []string{"", "d7294fcd-bf22-4371-86a4-c9337edc2421", "codex-internal", "relative/path.jsonl"} {
		if cindyStoredPathIsAbsolute(id) {
			t.Errorf("session id %q misdetected as absolute path", id)
		}
	}
}

func TestCindyClaudeTranscriptCandidates(t *testing.T) {
	home := t.TempDir()
	globalDir := filepath.Join(home, filepath.FromSlash(cindyStoreDirectory(runtime.GOOS)))
	workspace := "/tmp/work.space"
	custom := filepath.Join(home, "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	file := filepath.Join(custom, "projects", "-tmp-work-space", "claude-id.jsonl")
	writeFile(t, file, "{}\n")
	if got := cindyClaudeTranscript(globalDir, &workspace, "claude-id"); got != file {
		t.Fatalf("explicit Claude config path = %q, want %q", got, file)
	}

	legacy := filepath.Join(globalDir, "claude-home", "projects", "moved-project", "legacy-id.jsonl")
	writeFile(t, legacy, "{}\n")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got := cindyClaudeTranscript(globalDir, &workspace, "legacy-id"); got != legacy {
		t.Fatalf("legacy Claude fallback = %q, want %q", got, legacy)
	}
}

func TestScanCindy(t *testing.T) {
	home := t.TempDir()
	globalDir := filepath.Join(home, filepath.FromSlash(cindyStoreDirectory(runtime.GOOS)))
	dataOwnerID := "cmwd-profile"
	database := filepath.Join(globalDir, "cindy-"+dataOwnerID+".db")
	ownerDir := filepath.Join(globalDir, "owners", cindyOwnerDirName(dataOwnerID))
	transcript := filepath.Join(globalDir, "pi-agent-home", "sessions", "pi-session.jsonl")
	codexTranscript := filepath.Join(globalDir, "codex-home", "sessions", "2026", "11", "14", "rollout-codex-internal.jsonl")
	claudeTranscript := filepath.Join(home, ".claude", "projects", "--tmp-project", "claude-internal.jsonl")

	writeFile(t, transcript, strings.Join([]string{
		`{"type":"session","version":3,"id":"pi-internal","timestamp":"2026-11-12T05:31:02.066Z","cwd":"` + ownerDir + `"}`,
		`{"type":"message","timestamp":1790000000000,"message":{"role":"user","content":[{"type":"text","text":"Check Cindy"}]}}`,
		`{"type":"message","timestamp":1790000001000,"message":{"role":"assistant","content":[{"type":"text","text":"Done."}],"usage":{"input":10,"output":5,"cacheRead":3,"cacheWrite":2}}}`,
	}, "\n"))
	writeFile(t, claudeTranscript, strings.Join([]string{
		`{"type":"user","timestamp":"2026-11-14T03:00:00.000Z","cwd":"/tmp/project","message":{"role":"user","content":[{"type":"text","text":"Check Claude"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-14T03:00:01.000Z","sessionId":"claude-internal","message":{"role":"assistant","model":"claude-test","content":[{"type":"text","text":"Done."}],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":4}}}`,
	}, "\n"))
	writeFile(t, codexTranscript, strings.Join([]string{
		`{"timestamp":"2026-11-14T02:00:00.000Z","type":"turn_context","payload":{"model":"codex-test"}}`,
		`{"timestamp":"2026-11-14T02:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Implement it"}]}}`,
		`{"timestamp":"2026-11-14T02:00:01.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}}`,
		`{"timestamp":"2026-11-14T02:00:02.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":15,"cached_input_tokens":40,"cache_write_input_tokens":3}}}}`,
	}, "\n"))
	writeFile(t, filepath.Join(ownerDir, "boundary"), "owner")
	// A renamed backup database must not be treated as a profile candidate;
	// its stale mtime would otherwise lose anyway, but the name check makes it
	// deterministic.
	writeFile(t, database+".bak.2026-11-18T06-11-29-538Z", "backup")

	db, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT, working_dir TEXT, status TEXT, hidden_at INTEGER, created_at INTEGER, updated_at INTEGER, agent_kind TEXT, sdk_session_id TEXT)`,
		`INSERT INTO sessions VALUES ('hidden', 'Hidden', '` + ownerDir + `', 'active', 1, 1, 2, 'cc', NULL)`,
		`INSERT INTO sessions VALUES ('deleted', 'Deleted', '` + ownerDir + `', 'deleted', NULL, 1, 2, 'cc', NULL)`,
		`INSERT INTO sessions VALUES ('s1', 'Stored title', '` + ownerDir + `', 'active', NULL, 1790000000000, 1790000002000, 'cc', '` + transcript + `')`,
		`INSERT INTO sessions VALUES ('s2', 'Codex title', '/tmp/project', 'active', NULL, 1790000003000, 1790000004000, 'codex', 'codex-internal')`,
		`INSERT INTO sessions VALUES ('s3', 'Claude title', '/tmp/project', 'active', NULL, 1790000005000, 1790000006000, 'cc', 'claude-internal')`,
		`INSERT INTO sessions VALUES ('stale', 'Stale transcript', '/tmp/gone', 'active', NULL, 1789999000000, 1789999001000, 'pi', '` + filepath.Join(globalDir, "pi-agent-home", "sessions", "deleted-elsewhere.jsonl") + `')`,
		// Windows shape: sdk_session_id stores a POSIX path that
		// filepath.IsAbs rejects, yet it is still a transcript path.
		`INSERT INTO sessions VALUES ('posix', 'Windows legacy path', '` + ownerDir + `', 'active', NULL, 1790000007000, 1790000008000, 'pi', '` + filepath.ToSlash(transcript) + `')`,
		// Remote-agent shape: the Claude transcript stayed on the other
		// device, but the messages mirror backs the session locally.
		`INSERT INTO sessions VALUES ('remote', 'Remote Claude session', '/tmp/remote', 'active', NULL, 1790000009000, 1790000010000, 'cc', 'd7294fcd-bf22-4371-86a4-c9337edc2421')`,
		// Blank shape: created but never messaged — no transcript file, no
		// mirrored messages.
		`INSERT INTO sessions VALUES ('fresh', 'New CCS', '/tmp/fresh', 'active', NULL, 1790000011000, 1790000011000, 'cc', NULL)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	// The messages mirror: one remote cc session with the full turn mix, one
	// rewound row that must not surface, and an ask_user card that must not
	// become a chat turn.
	for _, statement := range []string{
		`CREATE TABLE messages (id TEXT PRIMARY KEY, client_id TEXT, session_id TEXT, role TEXT, content TEXT, tool_use_id TEXT, created_at INTEGER, agent_meta TEXT, rewind_at INTEGER, agent_kind TEXT)`,
		`INSERT INTO messages VALUES ('m1', NULL, 'remote', 'user', '{"text":"克隆仓库","images":[],"files":[]}', NULL, 1790000009000, NULL, NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m2', NULL, 'remote', 'thinking', '{"kind":"thinking","text":"先看环境","durationMs":27744,"finishedAt":1790000035968}', NULL, 1790000010000, NULL, NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m3', NULL, 'remote', 'tool_use', '{"toolUseId":"call-1","toolName":"Bash","input":{"command":"git clone https://example.invalid/repo.git","description":"克隆仓库"}}', 'call-1', 1790000020000, '{"model":"claude-test","usage":{"input":10,"output":5}}', NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m4', NULL, 'remote', 'tool_result', '{"type":"tool_result_compacted","version":1,"originalBytes":370,"compactedAt":1790000035968.0}', 'call-1', 1790000030000, NULL, NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m5', NULL, 'remote', 'tool_use', '{"toolUseId":"call-2","toolName":"Read","input":{"file_path":"/tmp/repo/go.mod"}}', 'call-2', 1790000040000, NULL, NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m6', NULL, 'remote', 'tool_result', '<tool_use_error>no such file</tool_use_error>', 'call-2', 1790000050000, NULL, NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m7', NULL, 'remote', 'assistant', '克隆完成', NULL, 1790000060000, '{"model":"claude-test","requestId":"req-1","usage":{"input":40,"output":6,"cacheRead":30,"cacheWrite":4}}', NULL, 'cc')`,
		// Same model step repeated on a second row: the requestId dedupes it.
		`INSERT INTO messages VALUES ('m7b', NULL, 'remote', 'thinking', '{"kind":"thinking","text":"尾巴"}', NULL, 1790000061000, '{"model":"claude-test","requestId":"req-1","usage":{"input":40,"output":6,"cacheRead":30,"cacheWrite":4}}', NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m8', NULL, 'remote', 'user', 'rewound away', NULL, 1790000070000, NULL, 1790000070000, 'cc')`,
		`INSERT INTO messages VALUES ('m9', NULL, 'remote', 'ask_user', '{"requestId":"q1","questions":[{"question":"继续吗"}]}', NULL, 1790000080000, '{"answers":{"继续吗":"好"},"cancelled":false}', NULL, 'cc')`,
		`INSERT INTO messages VALUES ('m10', NULL, 'remote', 'error', '{"message":"[PI_IMAGE_INPUT_UNSUPPORTED] unsupported","dismissed":true}', NULL, 1790000090000, NULL, NULL, 'cc')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if database, owner := activeCindyProfile(globalDir); database != filepath.Join(globalDir, "cindy-"+dataOwnerID+".db") || owner != ownerDir {
		t.Fatalf("active profile = %q/%q, want %q/%q", database, owner, filepath.Join(globalDir, "cindy-"+dataOwnerID+".db"), ownerDir)
	}

	sessions, err := ScanCindy(globalDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 7 {
		t.Fatalf("%d sessions, want 7", len(sessions))
	}

	// The never-messaged session is marked blank instead of carrying a
	// missing-transcript reference.
	fresh := sessions[0]
	if fresh.ID != "fresh" || fresh.Blank == nil || !*fresh.Blank || fresh.FilePath != nil {
		t.Fatalf("session %+v, want a blank session with no file", fresh)
	}

	// The remote session falls back to the messages mirror: a db#session-id
	// reference, the cindy-db format and a nonzero mirror size.
	remote := sessions[1]
	if remote.ID != "remote" || remote.transcriptFormat != "cindy-db" ||
		remote.FilePath == nil || *remote.FilePath != database+"#remote" ||
		remote.SizeBytes == 0 {
		t.Fatalf("session %+v, want the messages-mirror database reference", remote)
	}
	remoteEntries, err := LoadTranscript("cindy", remote)
	if err != nil {
		t.Fatal(err)
	}
	if len(remoteEntries) != 7 {
		t.Fatalf("%d mirror entries, want 7 (user, thinking, two tools, reply, tail thinking, error)", len(remoteEntries))
	}
	if remoteEntries[0].Role != RoleUser || remoteEntries[0].Text != "克隆仓库" {
		t.Fatalf("mirror entry 0 = %+v, want the unwrapped user text", remoteEntries[0])
	}
	if remoteEntries[1].Thinking != "先看环境" || remoteEntries[1].DurationMs != 27744 {
		t.Fatalf("mirror entry 1 = %+v, want the thinking text and duration", remoteEntries[1])
	}
	firstTool := remoteEntries[2].Tools[0]
	if firstTool.Name != "Bash" || firstTool.ID != "call-1" ||
		firstTool.Failed || !strings.Contains(firstTool.Output, "compacted by Cindy") ||
		!strings.Contains(firstTool.Output, "370") {
		t.Fatalf("first tool call = %+v, want the compacted-result notice", firstTool)
	}
	secondTool := remoteEntries[3].Tools[0]
	if secondTool.Name != "Read" || !secondTool.Failed || secondTool.Output == "" {
		t.Fatalf("second tool call = %+v, want the failed result", secondTool)
	}
	if remoteEntries[4].Text != "克隆完成" {
		t.Fatalf("mirror entry 4 = %+v, want the assistant reply", remoteEntries[4])
	}
	if remoteEntries[5].Thinking != "尾巴" {
		t.Fatalf("mirror entry 5 = %+v, want the tail thinking row", remoteEntries[5])
	}
	if remoteEntries[6].Role != RoleSystem || !strings.Contains(remoteEntries[6].Text, "PI_IMAGE_INPUT_UNSUPPORTED") {
		t.Fatalf("mirror entry 6 = %+v, want the engine error as a system notice", remoteEntries[6])
	}

	posixSession := sessions[2]
	if posixSession.ID != "posix" || posixSession.transcriptFormat != "pi" ||
		posixSession.FilePath == nil || filepath.Clean(*posixSession.FilePath) != filepath.Clean(transcript) {
		t.Fatalf("session %+v, want the POSIX-stored path resolved to its transcript", posixSession)
	}
	claudeSession := sessions[3]
	if claudeSession.ID != "s3" || claudeSession.Workspace != "/tmp/project" || claudeSession.transcriptFormat != "claude" ||
		claudeSession.Title == nil || *claudeSession.Title != "Claude title" ||
		claudeSession.SizeBytes == 0 ||
		claudeSession.FilePath == nil || *claudeSession.FilePath != claudeTranscript {
		t.Fatalf("session %+v, want stored metadata and its Claude transcript", claudeSession)
	}

	claudeEntries, err := LoadTranscript("cindy", claudeSession)
	if err != nil {
		t.Fatal(err)
	}
	if len(claudeEntries) != 2 || claudeEntries[0].Text != "Check Claude" || claudeEntries[1].Text != "Done." {
		t.Fatalf("Claude entries %+v, want its visible turns", claudeEntries)
	}

	codexSession := sessions[4]
	if codexSession.ID != "s2" || codexSession.Workspace != "/tmp/project" ||
		codexSession.Title == nil || *codexSession.Title != "Codex title" ||
		codexSession.SizeBytes == 0 ||
		codexSession.FilePath == nil || *codexSession.FilePath != codexTranscript {
		t.Fatalf("session %+v, want stored metadata and its Codex transcript", codexSession)
	}

	codexEntries, err := LoadTranscript("cindy", codexSession)
	if err != nil {
		t.Fatal(err)
	}
	if len(codexEntries) != 2 || codexEntries[0].Text != "Implement it" || codexEntries[1].Text != "Done." {
		t.Fatalf("Codex entries %+v, want its visible prompt", codexEntries)
	}

	session := sessions[5]
	if session.ID != "s1" || session.Workspace != ownerDir ||
		session.Title == nil || *session.Title != "Stored title" ||
		session.CreatedAt != 1790000000000 || session.UpdatedAt != 1790000002000 ||
		session.FilePath == nil || *session.FilePath != transcript {
		t.Fatalf("session %+v, want stored metadata and its Pi transcript", session)
	}

	entries, err := LoadTranscript("cindy", session)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Text != "Check Cindy" || entries[1].Text != "Done." {
		t.Fatalf("entries %+v, want both visible turns", entries)
	}

	usage, err := scanCindyUsage(globalDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.sessions) != 7 {
		t.Fatalf("%d usage sessions, want 7 (the stale-transcript row must not fail the module)", len(usage.sessions))
	}
	// The mirror-backed session aggregates usage from agent_meta: two model
	// steps (m3 without requestId, m7 with, its m7b repeat deduped away).
	var mirrorRecords []UsageRecord
	for _, record := range usage.records {
		if record.SessionID == "remote" {
			mirrorRecords = append(mirrorRecords, record)
		}
	}
	if len(mirrorRecords) != 2 {
		t.Fatalf("%d mirror usage records, want 2", len(mirrorRecords))
	}
	if r := mirrorRecords[0]; r.InputTokens != 10 || r.OutputTokens != 5 || r.Model == nil || *r.Model != "claude-test" ||
		r.UserPrompts != 1 || r.ToolCalls != 1 || r.ToolCallsByName == nil || (*r.ToolCallsByName)["Bash"] != 1 {
		t.Fatalf("mirror record 0 = %+v, want m3's usage with the prompt and its Bash call", r)
	}
	if r := mirrorRecords[1]; r.InputTokens != 40 || r.OutputTokens != 6 ||
		r.CacheReadTokens != 30 || r.CacheWriteTokens != 4 || r.ToolCalls != 1 ||
		r.UserPrompts != 0 || r.ActiveMs != 20000 {
		t.Fatalf("mirror record 1 = %+v, want m7's deduped usage with the Read call", r)
	}
	if len(usage.records) != 6 {
		t.Fatalf("%d usage records, want one per engine plus the two mirror steps", len(usage.records))
	}
	bySession := map[string]UsageRecord{}
	for _, record := range usage.records {
		bySession[record.SessionID] = record
	}
	if record := bySession["s3"]; record.AgentID != "cindy" || record.InputTokens != 100 || record.OutputTokens != 20 ||
		record.CacheReadTokens != 30 || record.CacheWriteTokens != 4 || record.Model == nil || *record.Model != "claude-test" {
		t.Fatalf("Claude usage record %+v", record)
	}
	if record := bySession["s2"]; record.AgentID != "cindy" || record.InputTokens != 60 || record.OutputTokens != 15 ||
		record.CacheReadTokens != 40 || record.CacheWriteTokens != 3 || record.Model == nil || *record.Model != "codex-test" {
		t.Fatalf("Codex usage record %+v", record)
	}
	record := bySession["s1"]
	if record.AgentID != "cindy" ||
		record.InputTokens != 10 || record.OutputTokens != 5 ||
		record.CacheReadTokens != 3 || record.CacheWriteTokens != 2 {
		t.Fatalf("usage record %+v, want Cindy session usage", record)
	}

	index, err := OpenSessionIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	if _, err := index.Refresh("cindy"); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		id       string
		first    string
		entryLen int
	}{
		{id: "s1", first: "Check Cindy", entryLen: 2},
		{id: "s2", first: "Implement it", entryLen: 2},
		{id: "s3", first: "Check Claude", entryLen: 2},
		{id: "remote", first: "克隆仓库", entryLen: 7},
	} {
		t.Run("indexed/"+fixture.id, func(t *testing.T) {
			indexed, err := index.Get("cindy", fixture.id)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := LoadTranscript("cindy", *indexed)
			if err != nil || len(entries) != fixture.entryLen || entries[0].Text != fixture.first {
				t.Fatalf("indexed transcript = %+v, %v; want %d entries starting with %q", entries, err, fixture.entryLen, fixture.first)
			}
		})
	}
}

// writeCindyStore creates a minimal Cindy store: a profile database holding
// the given session rows and the owner directory that proves its namespace.
func writeCindyStore(t *testing.T, store, dataOwnerID string, sessions []string) string {
	t.Helper()
	database := filepath.Join(store, "cindy-"+dataOwnerID+".db")
	writeFile(t, filepath.Join(store, "owners", cindyOwnerDirName(dataOwnerID), "boundary"), "owner")
	db, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statements := append([]string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT, working_dir TEXT, status TEXT, hidden_at INTEGER, created_at INTEGER, updated_at INTEGER, agent_kind TEXT, sdk_session_id TEXT)`,
	}, sessions...)
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

// The global and CN editions keep separate stores. Both are scanned and merged
// newest-first; a session id present in both is one history seen by two
// editions, and the newest copy wins. Engine transcripts resolve inside the
// store that owns the session.
func TestScanCindyMergesEveryEditionStore(t *testing.T) {
	home := t.TempDir()
	directories := cindyStoreDirectories(runtime.GOOS)
	globalStore := filepath.Join(home, filepath.FromSlash(directories[0]))
	cnStore := filepath.Join(home, filepath.FromSlash(directories[1]))

	writeCindyStore(t, globalStore, "global-owner", []string{
		`INSERT INTO sessions VALUES ('shared', 'Stale copy', '/tmp/project', 'active', NULL, 1, 1000, 'cc', NULL)`,
		`INSERT INTO sessions VALUES ('global-only', 'Global only', '/tmp/project', 'active', NULL, 1, 2000, 'cc', NULL)`,
	})
	rollout := filepath.Join(cnStore, "codex-home", "sessions", "2026", "11", "26", "rollout-2026-11-26T20-05-40-01a217bf.jsonl")
	writeFile(t, rollout, "{}\n")
	writeCindyStore(t, cnStore, "cn-owner", []string{
		`INSERT INTO sessions VALUES ('shared', 'Live copy', '/tmp/project', 'active', NULL, 1, 3000, 'cc', NULL)`,
		`INSERT INTO sessions VALUES ('cn-codex', 'CN codex', '/tmp/project', 'active', NULL, 1, 4000, 'codex', '01a217bf')`,
	})

	sessions := findResult(t, ScanSessions(home), "cindy").Sessions
	if len(sessions) != 3 {
		t.Fatalf("%d sessions, want 3 merged across both stores: %+v", len(sessions), sessions)
	}
	if sessions[0].ID != "cn-codex" || sessions[0].FilePath == nil || *sessions[0].FilePath != rollout {
		t.Fatalf("newest session = %+v, want the codex rollout resolved inside the CN store", sessions[0])
	}
	if sessions[1].ID != "shared" || sessions[1].Title == nil || *sessions[1].Title != "Live copy" {
		t.Fatalf("shared session = %+v, want the newer copy from the CN store", sessions[1])
	}
	if sessions[2].ID != "global-only" {
		t.Fatalf("third session = %+v, want the global-only session", sessions[2])
	}
}

// Usage aggregates every Cindy store, and a session present in two stores is
// counted once from the store holding the newest copy.
func TestScanAllUsageMergesCindyStores(t *testing.T) {
	home := t.TempDir()
	directories := cindyStoreDirectories(runtime.GOOS)
	globalStore := filepath.Join(home, filepath.FromSlash(directories[0]))
	cnStore := filepath.Join(home, filepath.FromSlash(directories[1]))
	project := filepath.Join(home, ".claude", "projects", cindyClaudeProjectKey("/tmp/project"))
	claudeFixture := func(id string, inputTokens int) {
		writeFile(t, filepath.Join(project, id+".jsonl"), fmt.Sprintf(
			`{"type":"assistant","timestamp":"2026-11-14T03:00:01.000Z","sessionId":%q,"message":{"role":"assistant","model":"test","content":[{"type":"text","text":"Done"}],"usage":{"input_tokens":%d,"output_tokens":20}}}`+"\n", id, inputTokens))
	}
	claudeFixture("claude-shared", 100)
	claudeFixture("claude-global", 10)
	claudeFixture("claude-cn", 20)
	writeCindyStore(t, globalStore, "global-owner", []string{
		`INSERT INTO sessions VALUES ('shared', 'Stale copy', '/tmp/project', 'active', NULL, 1, 1000, 'cc', 'claude-shared')`,
		`INSERT INTO sessions VALUES ('global-only', 'Global only', '/tmp/project', 'active', NULL, 1, 2000, 'cc', 'claude-global')`,
	})
	writeCindyStore(t, cnStore, "cn-owner", []string{
		`INSERT INTO sessions VALUES ('shared', 'Live copy', '/tmp/project', 'active', NULL, 1, 3000, 'cc', 'claude-shared')`,
		`INSERT INTO sessions VALUES ('cn-only', 'CN only', '/tmp/project', 'active', NULL, 1, 4000, 'cc', 'claude-cn')`,
	})

	report := ScanAllUsageDetailed(home)
	if len(report.Failures) != 0 {
		t.Fatalf("usage scan failed: %v", report.Failures)
	}
	inputs := map[string]float64{}
	for _, record := range report.Scan.Records {
		if record.AgentID == "cindy" {
			inputs[record.SessionID] += record.InputTokens
		}
	}
	if len(inputs) != 3 || inputs["shared"] != 100 || inputs["global-only"] != 10 || inputs["cn-only"] != 20 {
		t.Fatalf("cindy input tokens by session = %v, want each session counted once", inputs)
	}
	ids := []string{}
	for _, session := range report.Scan.Sessions {
		if session.AgentID == "cindy" {
			ids = append(ids, session.ID)
		}
	}
	if !slices.Equal(ids, []string{"cn-only", "shared", "global-only"}) {
		t.Fatalf("cindy usage sessions = %v, want the three merged sessions newest-first", ids)
	}
}

// Cindy's Claude engine writes into Claude Code's own store. The JSONL
// fallback and the usage module skip every session Cindy claims, so such a
// transcript is listed and counted under Cindy alone. Claims cover hidden
// rows, the other edition and a profile that is not the active one; a legacy
// row storing a transcript path is read as Pi and claims nothing, and a
// database that cannot be read contributes nothing without failing the
// Claude scan.
func TestClaudeReadersSkipCindyClaudeSessions(t *testing.T) {
	home := t.TempDir()
	directories := cindyStoreDirectories(runtime.GOOS)
	globalStore := filepath.Join(home, filepath.FromSlash(directories[0]))
	cnStore := filepath.Join(home, filepath.FromSlash(directories[1]))
	project := filepath.Join(home, ".claude", "projects", cindyClaudeProjectKey("/tmp/project"))
	transcript := func(id string, inputTokens int) string {
		return fmt.Sprintf(`{"type":"user","sessionId":%[1]q,"cwd":"/tmp/project","timestamp":"2026-11-22T07:28:39.708Z","message":{"role":"user","content":[{"type":"text","text":"Prompt %[1]s"}]}}`+"\n"+
			`{"type":"assistant","sessionId":%[1]q,"timestamp":"2026-11-22T07:28:46.465Z","message":{"role":"assistant","model":"claude-test","content":[{"type":"text","text":"Done"}],"usage":{"input_tokens":%[2]d,"output_tokens":20}}}`+"\n", id, inputTokens)
	}
	for id, inputTokens := range map[string]int{"claude-own": 1, "claude-global": 10, "claude-hidden": 100, "claude-cn": 1000, "claude-imported": 10000, "claude-legacy": 100000} {
		writeFile(t, filepath.Join(project, id+".jsonl"), transcript(id, inputTokens))
	}
	writeCindyStore(t, globalStore, "global-owner", []string{
		`INSERT INTO sessions VALUES ('global', 'Global Claude', '/tmp/project', 'active', NULL, 1, 2000, 'cc', 'claude-global')`,
		// A hidden row still owns its transcript: it must not resurface under Claude Code.
		`INSERT INTO sessions VALUES ('hidden', 'Hidden Claude', '/tmp/project', 'active', 1, 1, 1000, 'cc', 'claude-hidden')`,
		`INSERT INTO sessions VALUES ('legacy', 'Legacy path', '/tmp/project', 'active', NULL, 1, 3000, 'cc', '` + filepath.Join(project, "claude-legacy.jsonl") + `')`,
	})
	writeCindyStore(t, cnStore, "cn-owner", []string{
		`INSERT INTO sessions VALUES ('cn', 'CN Claude', '/tmp/project', 'active', NULL, 1, 4000, 'cc', 'claude-cn')`,
	})
	// Not the active profile (older database), yet it ran the session it names.
	otherProfile := writeCindyStore(t, globalStore, "other-owner", []string{
		`INSERT INTO sessions VALUES ('other', 'Other profile Claude', '/tmp/project', 'active', NULL, 1, 5000, 'cc', 'claude-imported')`,
	})
	setMtime(t, otherProfile, time.Now().Add(-time.Hour))
	broken := filepath.Join(cnStore, "cindy-broken.db")
	writeFile(t, broken, "not a database")
	setMtime(t, broken, time.Now().Add(-time.Hour))

	claims := cindyClaudeSessionClaims(home)
	if len(claims) != 4 || !claims["claude-global"] || !claims["claude-hidden"] || !claims["claude-cn"] || !claims["claude-imported"] || claims["claude-legacy"] {
		t.Fatalf("claims = %v, want the four Cindy Claude sessions and nothing else", claims)
	}

	results := ScanSessions(home)
	claude := findResult(t, results, "claude")
	claudeIDs := sessionIDs(claude.Sessions)
	slices.Sort(claudeIDs)
	if !slices.Equal(claudeIDs, []string{"claude-legacy", "claude-own"}) {
		t.Fatalf("claude sessions = %v, want only Claude Code's own and the unclaimed legacy transcript", claudeIDs)
	}
	if ids := sessionIDs(findResult(t, results, "cindy").Sessions); !slices.Equal(ids, []string{"cn", "legacy", "global"}) {
		t.Fatalf("cindy sessions = %v, want its visible sessions newest-first", ids)
	}

	report := ScanAllUsageDetailed(home)
	if len(report.Failures) != 0 {
		t.Fatalf("usage scan failed: %v", report.Failures)
	}
	inputs := map[string]float64{}
	for _, record := range report.Scan.Records {
		inputs[record.AgentID+"/"+record.SessionID] += record.InputTokens
	}
	if want := map[string]float64{"claude/claude-own": 1, "claude/claude-legacy": 100000, "cindy/global": 10, "cindy/cn": 1000}; !maps.Equal(inputs, want) {
		t.Fatalf("input tokens by agent/session = %v, want %v", inputs, want)
	}
	usageAgents := map[string]int{}
	for _, session := range report.Scan.Sessions {
		usageAgents[session.AgentID]++
	}
	if usageAgents["claude"] != 2 || usageAgents["cindy"] != 3 {
		t.Fatalf("usage sessions by agent = %v, want 2 claude and 3 cindy", usageAgents)
	}
}

// The sessions-index.json fast path never opens the transcripts, so it skips
// claimed sessions by id too; a project whose only indexed session is claimed
// falls back to the JSONL listing, which skips the same file.
func TestClaudeIndexFastPathSkipsCindyClaudeSessions(t *testing.T) {
	home := t.TempDir()
	directories := cindyStoreDirectories(runtime.GOOS)
	indexed := func(project string, ids ...string) {
		t.Helper()
		entries := []map[string]any{}
		for _, id := range ids {
			file := filepath.Join(home, ".claude", "projects", project, id+".jsonl")
			// Without a cwd line the fallback scan would drop the file, so a
			// listed session proves the index was used.
			writeFile(t, file, "{}\n")
			entries = append(entries, map[string]any{"sessionId": id, "fullPath": file, "projectPath": "/tmp/" + project, "summary": "Indexed " + id})
		}
		raw, err := json.Marshal(map[string]any{"entries": entries})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(home, ".claude", "projects", project, "sessions-index.json"), string(raw))
	}
	indexed("-tmp-mixed", "claude-own", "claude-global")
	indexed("-tmp-cindy-only", "claude-cn")
	// Its only index entry claimed, the second project falls back to the JSONL
	// listing, so give that file a real cwd line: the skip, not empty content,
	// must be what keeps it out.
	writeFile(t, filepath.Join(home, ".claude", "projects", "-tmp-cindy-only", "claude-cn.jsonl"),
		`{"type":"user","cwd":"/tmp/-tmp-cindy-only","timestamp":"2026-11-22T07:28:39.708Z","message":{"role":"user","content":[{"type":"text","text":"Claimed"}]}}`+"\n")
	writeCindyStore(t, filepath.Join(home, filepath.FromSlash(directories[0])), "global-owner", []string{
		`INSERT INTO sessions VALUES ('global', 'Global Claude', '/tmp/-tmp-mixed', 'active', NULL, 1, 2000, 'cc', 'claude-global')`,
	})
	writeCindyStore(t, filepath.Join(home, filepath.FromSlash(directories[1])), "cn-owner", []string{
		`INSERT INTO sessions VALUES ('cn', 'CN Claude', '/tmp/-tmp-cindy-only', 'active', NULL, 1, 4000, 'cc', 'claude-cn')`,
	})

	sessions, err := ScanClaude(filepath.Join(home, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "claude-own" || sessions[0].Title == nil || *sessions[0].Title != "Indexed claude-own" {
		t.Fatalf("sessions = %+v, want only the indexed Claude Code session", sessions)
	}
}
