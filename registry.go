package agentsession

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// agentDef is one agent's store location, display name, readers and
// capability bits. canDelete is reported to consumers as canDeleteSessions;
// deleting sessions is the consumer's job, this library only reads.
type agentDef struct {
	id        string
	name      string
	directory string
	// extraDirectories are additional store roots scanned and merged into the
	// same agent. Cindy's global and CN editions write to different userData
	// directories, so one agent covers both histories.
	extraDirectories []string
	scan             func(string) ([]SessionInfo, error)
	loadTranscript   func(SessionInfo) ([]Entry, error)
	usageScan        func(string) (*usageModuleResult, error)
	usageOrder       int
	canDelete        bool
	// signatureRoots and signatureFiles select subtrees and top-level file
	// patterns to sign. When both are empty, sign the whole store.
	signatureRoots []string
	signatureFiles []string
	// indexSignatureExtra folds data from outside the agent's stores into its
	// index signature. Claude's rows depend on the sessions Cindy's Claude
	// engine claims inside ~/.claude, and a claim can change without a change
	// under ~/.claude itself.
	indexSignatureExtra func(home string) string
}

// agents is in display order, matching agent-view's AGENTS array. Agents that
// are only detected but never scanned (qwen) are not listed.
var agents = []agentDef{
	{id: "claude", name: "Claude Code", directory: ".claude", scan: ScanClaude, loadTranscript: parseClaudeTranscript, usageScan: scanClaudeUsage, usageOrder: 1, canDelete: true,
		indexSignatureExtra: cindyClaudeClaimsSignature},
	{id: "codex", name: "Codex", directory: ".codex", scan: ScanCodex, loadTranscript: parseCodexTranscript, usageScan: scanCodexUsage, usageOrder: 2, canDelete: true},
	{id: "gemini", name: "Gemini CLI", directory: ".gemini", scan: ScanGemini, loadTranscript: parseGeminiTranscript},
	{id: "cursor", name: "Cursor", directory: ".cursor", scan: ScanCursor, loadTranscript: parseCursorTranscript},
	{id: "opencode", name: "OpenCode", directory: ".local/share/opencode", scan: ScanOpenCode, loadTranscript: parseSessionDBTranscript, usageScan: scanOpenCodeUsage, usageOrder: 8},
	{id: "zcode", name: "ZCode", directory: ".zcode", scan: ScanZcode, loadTranscript: parseSessionDBTranscript, usageScan: scanZcodeUsage, usageOrder: 3},
	{id: "cindy", name: "Cindy", directory: cindyStoreDirectory(runtime.GOOS), scan: ScanCindy, loadTranscript: parseCindyTranscript, usageScan: scanCindyUsage, usageOrder: 7,
		extraDirectories: cindyStoreDirectories(runtime.GOOS)[1:],
		signatureRoots:   []string{"owners", "pi-agent-home", "codex-home", "claude-home"},
		signatureFiles:   []string{"cindy-*.db", "cindy-*.db-wal"}},
	{id: "workbuddy", name: "WorkBuddy", directory: ".workbuddy", scan: ScanWorkbuddy, loadTranscript: parseWorkbuddyTranscript, usageScan: scanWorkbuddyUsage, usageOrder: 4},
	{id: "pi", name: "Pi", directory: ".pi", scan: ScanPi, loadTranscript: parsePiTranscript, usageScan: scanPiUsage, usageOrder: 6},
	{id: "dsh", name: "Deepseek Harness", directory: ".dsh", scan: ScanDsh, loadTranscript: parseDshTranscript, usageScan: scanDshUsage, usageOrder: 5},
	{id: "grok", name: "Grok Build", directory: ".grok", scan: ScanGrok, loadTranscript: parseGenericTranscript, usageScan: scanGrokUsage, usageOrder: 9},
	{id: "qoder", name: "Qoder", directory: ".qoder", scan: ScanQoder, loadTranscript: parseClaudeTranscript, usageScan: scanQoderUsage, usageOrder: 10},
	{id: "qoder-cn", name: "Qoder CN", directory: ".qoder-cn", scan: ScanQoder, loadTranscript: parseClaudeTranscript, usageScan: scanQoderCnUsage, usageOrder: 11},
	{id: "kimi", name: "Kimi", directory: ".kimi", scan: ScanKimi, loadTranscript: parseKimiTranscript},
	{id: "kimi-code", name: "Kimi Code", directory: ".kimi-code", scan: ScanKimiCode, loadTranscript: parseKimiCodeTranscript},
	{id: "hermes", name: "Hermes", directory: ".hermes", scan: ScanHermes, loadTranscript: parseHermesTranscript, usageScan: scanHermesUsage, usageOrder: 12},
}

// KnownAgentIDs returns every registered agent id in registry order.
func KnownAgentIDs() []string {
	ids := make([]string, 0, len(agents))
	for _, def := range agents {
		ids = append(ids, def.id)
	}
	return ids
}

// UsageAgentIDs returns agents with usage extraction in aggregation order.
func UsageAgentIDs() []string {
	ids := make([]string, 0, len(usageModules))
	for _, def := range usageModules {
		ids = append(ids, def.id)
	}
	return ids
}

// IsKnownAgent reports whether id is registered.
func IsKnownAgent(id string) bool {
	return lookupAgent(id) != nil
}

func lookupAgent(id string) *agentDef {
	for index := range agents {
		if agents[index].id == id {
			return &agents[index]
		}
	}
	return nil
}

// AgentScanFailure identifies an agent whose store could not be scanned.
type AgentScanFailure struct {
	AgentID   string
	AgentName string
	Directory string
	Err       error
}

func (failure AgentScanFailure) Error() string {
	return fmt.Sprintf("%s (%s): %v", failure.AgentID, failure.Directory, failure.Err)
}

func (failure AgentScanFailure) Unwrap() error { return failure.Err }

// SessionScanReport retains partial success while making failed agents visible.
type SessionScanReport struct {
	Results  []SessionScanResult
	Failures []AgentScanFailure
}

// ScanSessionsDetailed scans every registered agent under home in parallel.
// A failure removes only that agent's sessions and is reported to the caller.
func ScanSessionsDetailed(home string) SessionScanReport {
	results := make([]SessionScanResult, len(agents))
	failures := make([][]AgentScanFailure, len(agents))
	var wg sync.WaitGroup
	for i := range agents {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			def := agents[i]
			result := SessionScanResult{
				AgentID:   def.id,
				AgentName: def.name,
				Sessions:  []SessionInfo{},
			}
			stores := presentStores(agentStorePaths(home, def))
			sessions, err := scanAgentStores(def, stores)
			if err != nil {
				failures[i] = append(failures[i], AgentScanFailure{AgentID: def.id, AgentName: def.name, Directory: strings.Join(stores, "; "), Err: err})
			} else if sessions != nil {
				result.Sessions = sessions
			}
			result.CanDeleteSessions = &def.canDelete
			results[i] = result
		}(i)
	}
	wg.Wait()
	return SessionScanReport{Results: results, Failures: joinAgentFailures(failures)}
}

// agentStorePath returns the primary store root of an agent under home.
func agentStorePath(home string, def agentDef) string {
	return agentStorePaths(home, def)[0]
}

// agentStorePaths lists every store root of an agent under home, primary
// first. An agent with extraDirectories (Cindy) is scanned in all of them.
func agentStorePaths(home string, def agentDef) []string {
	relatives := append([]string{def.directory}, def.extraDirectories...)
	paths := make([]string, len(relatives))
	for i, relative := range relatives {
		paths[i] = resolveAgentStore(home, def.id, relative)
	}
	return paths
}

// resolveAgentStore places one relative store directory under home. Cindy on
// Windows follows a redirected APPDATA when it is absolute and the scan
// targets the current user, matching Electron's appData resolution; each
// edition keeps its own directory name under that root.
func resolveAgentStore(home, agentID, relative string) string {
	if agentID == "cindy" && runtime.GOOS == "windows" && strings.HasPrefix(filepath.ToSlash(relative), "AppData/Roaming/") {
		if userHome, err := os.UserHomeDir(); err == nil && sameCindyWindowsPath(home, userHome) {
			if appData := cindyWindowsAppData(); appData != "" {
				return filepath.Join(appData, filepath.Base(filepath.FromSlash(relative)))
			}
		}
	}
	return filepath.Join(home, relative)
}

// presentStores keeps the store roots that exist on disk. An agent with
// several optional roots is simply not installed in the missing ones.
func presentStores(paths []string) []string {
	present := make([]string, 0, len(paths))
	for _, path := range paths {
		if !storeRootAbsent(path) {
			present = append(present, path)
		}
	}
	return present
}

// scanAgentStores scans an agent's stores and merges the sessions into one
// newest-first list. A store that disappears mid-scan is skipped like an
// absent one; any other read error names the store that failed, so a broken
// edition is not mistaken for a missing one.
func scanAgentStores(def agentDef, stores []string) ([]SessionInfo, error) {
	if len(stores) == 0 {
		return []SessionInfo{}, nil
	}
	groups := make([][]SessionInfo, len(stores))
	for i, store := range stores {
		sessions, err := def.scan(store)
		if err != nil {
			if isAbsentStore(store, err) {
				continue
			}
			return nil, fmt.Errorf("%s: %w", store, err)
		}
		groups[i] = sessions
	}
	if len(stores) == 1 {
		if groups[0] == nil {
			return []SessionInfo{}, nil
		}
		return groups[0], nil
	}
	sessions, _ := mergeStoreSessions(groups)
	return sessions, nil
}

// mergeStoreSessions combines per-store session lists into one list ordered by
// newest activity. A session id present in two stores is one session seen by
// both editions (an account whose history was copied across), so it is kept
// once from the store holding the newest copy. The second return value maps
// each merged session to the index of the store it came from.
func mergeStoreSessions(groups [][]SessionInfo) ([]SessionInfo, []int) {
	type positioned struct {
		session SessionInfo
		store   int
	}
	position := map[string]int{}
	merged := []positioned{}
	for store, group := range groups {
		for _, session := range group {
			if at, ok := position[session.ID]; ok {
				current := merged[at].session
				if session.UpdatedAt > current.UpdatedAt ||
					session.UpdatedAt == current.UpdatedAt && session.SizeBytes > current.SizeBytes {
					merged[at] = positioned{session: session, store: store}
				}
				continue
			}
			position[session.ID] = len(merged)
			merged = append(merged, positioned{session: session, store: store})
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].session.UpdatedAt > merged[j].session.UpdatedAt
	})
	sessions := make([]SessionInfo, len(merged))
	origins := make([]int, len(merged))
	for i, entry := range merged {
		sessions[i] = entry.session
		origins[i] = entry.store
	}
	return sessions, origins
}

// agentStoresSignature hashes every store root of an agent into one signature.
// A single-root agent keeps its plain store signature; a multi-store agent
// folds each root in, so a change in either of Cindy's editions invalidates
// the agent's indexed rows. An absent root hashes as missing, so a store that
// appears later is noticed as well. An agent with indexSignatureExtra folds
// that in under home, so its rows are rebuilt when the outside data changes.
func agentStoresSignature(home string, def agentDef, roots []string) (string, error) {
	if len(roots) == 1 && def.indexSignatureExtra == nil {
		return agentStoreSignatureFor(def, roots[0])
	}
	hasher := sha256.New()
	for _, root := range roots {
		signature, err := agentStoreSignatureFor(def, root)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hasher, "%s\x00%s\n", root, signature)
	}
	if def.indexSignatureExtra != nil {
		fmt.Fprintf(hasher, "extra\x00%s\n", def.indexSignatureExtra(home))
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// agentStoreSignatureFor hashes the file tree the index uses to decide
// whether an agent's store changed, using any configured subtree and file
// filters to exclude unrelated data such as Electron caches.
func agentStoreSignatureFor(def agentDef, root string) (string, error) {
	if len(def.signatureRoots) == 0 && len(def.signatureFiles) == 0 {
		return agentStoreSignature(root)
	}
	hasher := sha256.New()
	fmt.Fprintf(hasher, "%s\x00\n", root)
	for _, name := range def.signatureRoots {
		signature, err := agentStoreSignature(filepath.Join(root, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hasher, "%s=%s\n", name, signature)
	}
	if len(def.signatureFiles) > 0 {
		entries, err := os.ReadDir(root)
		if err != nil && !isAbsentStore(root, err) {
			return "", err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			for _, pattern := range def.signatureFiles {
				matched, err := filepath.Match(pattern, entry.Name())
				if err != nil {
					return "", err
				}
				if !matched {
					continue
				}
				info, err := entry.Info()
				if errors.Is(err, os.ErrNotExist) {
					break
				}
				if err != nil {
					return "", err
				}
				fmt.Fprintf(hasher, "%s\x00%d\x00%d\x00\n", entry.Name(), info.Size(), info.ModTime().UnixNano())
				break
			}
		}
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func joinAgentFailures(groups [][]AgentScanFailure) []AgentScanFailure {
	out := []AgentScanFailure{}
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

// isAbsentStore separates a normal absent agent store from a broken one. On
// Windows, opening a regular file as a directory fails with "the system
// cannot find the path specified", which satisfies errors.Is(err,
// os.ErrNotExist) even though the store exists; the Lstat fallback only
// treats the error as absence when the path is really missing.
func isAbsentStore(directory string, err error) bool {
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	_, statErr := os.Lstat(directory)
	return errors.Is(statErr, os.ErrNotExist)
}

// ScanSessions preserves the original empty-on-error convenience API. Use
// ScanSessionsDetailed when an empty store must be distinguished from a failure.
func ScanSessions(home string) []SessionScanResult {
	return ScanSessionsDetailed(home).Results
}
