# Cindy — session store format & parsing

How Cindy stores local sessions, and how this SDK reads them without crossing
its account boundary.

## At a glance

| Property | Value |
|---|---|
| Agent id | `cindy` |
| Display name | Cindy |
| Store directory | One per edition, all scanned and merged: `~/Library/Application Support/Cindy` (CN build, `com.xd.cindycn`) and `~/Library/Application Support/CindyGlobal` (global build) on macOS; `%APPDATA%\Cindy` / `%APPDATA%\CindyGlobal` on Windows; `~/.config/Cindy` / `~/.config/CindyGlobal` on Linux |
| Session scanner | `ScanCindy` (`cindy.go`) |
| Transcript loader | `parseCindyTranscript` (`transcript.go`) |
| Usage module | `scanCindyUsage` (`usage_cindy.go`) |
| Store format | SQLite session metadata + engine-specific JSONL transcripts |

Cindy supports three engines. `sessions.agent_kind` identifies `pi`, `codex` or
`cc` (Claude Code), and `sdk_session_id` supplies a path for legacy Pi rows or
an engine-native session ID for newer rows. The owner path is a namespace for
bot files, memories and dialogue workspaces, not the transcript directory.

## On-disk layout

```
~/Library/Application Support/Cindy/         # CN build (com.xd.cindycn); the global
~/Library/Application Support/CindyGlobal/   # build uses CindyGlobal instead. Windows:
                                                # %APPDATA%\Cindy / %APPDATA%\CindyGlobal,
                                                # Linux: ~/.config/Cindy / ~/.config/CindyGlobal
  cindy-<dataOwnerId>.db                    # active profile's session metadata
  owners/<ownerKey>/                        # account-scoped workspace namespace
  pi-agent-home/sessions/*.jsonl            # legacy Pi transcript and usage
  codex-home/sessions/YYYY/MM/DD/*.jsonl    # embedded Codex rollouts
  claude-home/projects/<key>/<id>.jsonl     # legacy dev Claude fallback

$CLAUDE_CONFIG_DIR/projects/<key>/<id>.jsonl # explicit Claude config, if set
~/.claude/projects/<key>/<id>.jsonl          # current shared Claude store
```

`ownerKey` is the first 20 lowercase hex characters of
`SHA-256(dataOwnerId)`. `cindyOwnerDirName` implements this mapping.
`activeCindyProfile` selects the top-level profile with the newest database/WAL
activity and requires its owner directory. This avoids merging accounts after
an account switch. Only `cindy-*.db` files are profile candidates, so a backup
renamed `cindy-<id>.db.bak.<timestamp>` no longer matches.
Legacy rows store POSIX transcript paths (`/Users/...`). On Windows those fail
`filepath.IsAbs` yet are still paths, so a leading `/` counts as absolute when
distinguishing a stored transcript path from an engine-native session id.

## Editions and store merging

Cindy ships as a global build and a CN build (`com.xd.cindycn`). They are
separate Electron apps with separate `userData` directories: the global build
names its store `CindyGlobal`, the CN build keeps the default app name
`Cindy`. The registry lists both under the single `cindy` agent
(`directory` plus `extraDirectories`), and every scan path — sessions, usage
and the session index — runs over each store that exists on disk:

- sessions from all stores are merged newest-first;
- a session id present in two stores is one session seen by both editions (an
  account whose history was copied across), kept once from the store holding
  the newest copy (`mergeStoreSessions` in `registry.go`);
- usage records follow the winning copy, so a copied history is not counted
  twice;
- the index signature folds every store, so a change in either invalidates the
  agent's rows;
- a store that does not exist is skipped; a store that exists but cannot be
  read is reported as a failure naming that store.

Each store still picks its own active profile (`cindy-*.db` plus
`owners/`), so the account boundary described below applies per edition and
never merges profiles across stores.

## Claude's shared store

Claude Code is the one engine whose transcripts Cindy does not keep to itself:
a `cc` session is written into Claude Code's own store (`~/.claude/projects`,
or `$CLAUDE_CONFIG_DIR`), so the `claude` agent would read the same file a
second time and count its tokens, requests and cost again. The Claude readers
therefore skip every session a Cindy profile claims:

- `cindyClaudeSessionClaims` (`cindy.go`) collects the `sdk_session_id` of each
  `cc` row from every profile database of both editions under the same home —
  hidden rows included, since a session Cindy hides must not resurface as
  Claude Code's. A legacy row that stores a transcript path is read as Pi here
  and claims nothing.
- Claude Code's session list (index fast path and JSONL fallback) and its
  usage module skip those ids, so the transcript is listed and counted once,
  under Cindy.
- A profile database that cannot be read contributes no claims instead of
  failing the Claude scan; its sessions are then listed under Claude Code
  until it is readable again.
- The session index folds a hash of the claims into Claude's store signature
  (`cindyClaudeClaimsSignature`), so a claim that changes without a change
  under `~/.claude` — Cindy adopting an existing Claude Code transcript —
  still rebuilds Claude's rows, while Cindy's other activity leaves them alone.

## Session scanning

The scanner opens the selected database read-only, reads `sessions` ordered by
`updated_at DESC`, and skips rows with non-null `hidden_at` or status
`deleted` / `hidden`.

| Field | Source |
|---|---|
| `ID` | Cindy's `sessions.id`, never the engine-native ID |
| `Workspace` | `sessions.working_dir` |
| `Title` | `ToTitle(sessions.title)` |
| `CreatedAt` / `UpdatedAt` | `sessions.created_at` / `updated_at` as epoch ms |
| `FilePath` | Resolved engine transcript path |
| `SizeBytes` | Transcript file size, or `0` when missing |
| Internal transcript format | Derived from `agent_kind`; persisted in the derived session index, not emitted as JSON |

Absolute Pi paths are retained, including older rows whose `agent_kind` is
`cc`. Relative Codex IDs are matched against the embedded rollout filename.
Claude paths use the workspace and native session ID: its project key replaces
non-alphanumeric characters with `-` and is limited to 200 bytes. The SDK checks
`CLAUDE_CONFIG_DIR`, `~/.claude`, then Cindy's legacy `claude-home`; a direct
miss falls back to a filename lookup to account for moved sessions.

## Transcript and usage

The engine recorded during scanning is authoritative; the parser does not infer
format from a filename. The session index stores this metadata and its scanner
version invalidates older derived rows.

| Engine | Transcript | Usage |
|---|---|---|
| Pi / legacy absolute path | `parsePiTranscript` | `scanPiSessionUsage`: direct `message.usage` token fields |
| Codex | `parseCodexTranscript` | `scanCodexUsageRecords`: deltas of cumulative `token_count` totals |
| Claude Code | `parseClaudeTranscript` | `scanClaudeUsageRecords`: per-turn `message.usage` token fields |
| Missing file (any engine) | `parseCindyDBTranscript` (`transcript_cindy_db.go`): the messages mirror | `scanCindyMirrorUsage` (`usage_cindy.go`): aggregates the per-row `agent_meta.usage` objects |

The shared engine implementations preserve their native model, prompt, tool and
active-time semantics. Output records replace only `SessionID` and `AgentID`
with Cindy's profile ID and `cindy`. A missing transcript contributes session
metadata with no usage records; an unknown engine returns an explicit error
rather than silently applying Pi semantics.

See [pi.md](pi.md), [codex.md](codex.md) and [claude.md](claude.md) for each
engine's event mapping and aggregation rules.

## Remote sessions and the messages mirror

Cindy mirrors every visible turn of every session in the profile database's
`messages` table — including sessions whose engine ran on another device
(remote agents) and legacy rows whose stored transcript path belongs to a
different home. When the resolved engine transcript is missing locally, the
scanner falls back to that mirror:

- `FilePath` becomes `<profile-db>#<session-id>`, the same database-reference
  convention the OpenCode/Zcode loaders use;
- the internal transcript format is `cindy-db`, handled by
  `parseCindyDBTranscript` (`transcript_cindy_db.go`);
- `SizeBytes` is the summed `content` + `agent_meta` length of the session's
  non-rewound messages.

The mirror parser reads rows ordered by `created_at`:

| `role` | Output |
|---|---|
| `user` | text entry; a `{"text": …}` JSON envelope is unwrapped, images/files ignored |
| `assistant` | text entry (plain text) |
| `thinking` | thinking entry with `text` and `durationMs` |
| `tool_use` | tool card from `{toolUseId, toolName, input}` |
| `tool_result` | matched back onto its tool card by `tool_use_id`; `<tool_use_error>` marks failure; a `tool_result_compacted` envelope renders as a compaction notice, other structured payloads as a one-line summary |
| `error` | system notice with the engine error message |
| `system`, `agent_switch`, `ask_user`, `progress` | internal bookkeeping, skipped |

Rows with a non-null `rewind_at` are excluded.

Mirror-backed usage aggregates `agent_meta.usage` per row: every row of one
model step repeats that step's usage object (non-assistant rows carry a zero
placeholder), so usage counts once per distinct `requestId` — deduped by
timestamp and token counts for rows without one — and zero rows are skipped.
The usage keys differ per engine shape (`input`/`output`/`cacheRead`/
`cacheWrite` or `inputTokens`/`outputTokens`/`cacheReadTokens`/
`cacheWriteTokens`). Prompts and tool calls feed the same `SessionTally`
intervals the engine extractors use.

The session index persists `transcript_format`, and bumping
`sessionIndexScannerVersion` rebuilds derived rows so pre-mirror indexes pick
up the new references.

## Quirks

- Multiple `cindy-*.db` files can coexist after account switches. The SDK uses
  database/WAL activity to identify the recently active profile in each store;
  it does not merge profiles within a store. Backup files
  (`cindy-<id>.db.bak.*`) are ignored.
- For the current Windows user, session, usage and index scans use
  `%APPDATA%\Cindy` and `%APPDATA%\CindyGlobal` when `APPDATA` is absolute. If
  it is unset or relative, or the caller targets a different home, they use
  `<home>\AppData\Roaming\Cindy` and `<home>\AppData\Roaming\CindyGlobal`. A
  redirected `APPDATA` does not move the shared Claude store out of the user's
  home.
- A session with no transcript file and no mirrored messages was created
  but never messaged; it is marked `Blank` so consumers can show an empty
  chat instead of a read error.
- A missing transcript still emits the metadata row with zero size — or the
  messages-mirror reference when the mirror has content for it.
- A Claude workspace move can change the project key, so direct-path lookup is
  not the only discovery mechanism.
- The SQLite file may be open while Cindy is running. The SDK opens it
  read-only with a short busy timeout.
- The store directory mixes session data with Electron caches (Cache,
  GPUCache, blob storage) that churn constantly. The session index signs only
  the session-data subdirectories (`owners`, `pi-agent-home`, `codex-home`,
  `claude-home`) and the top-level `cindy-*.db` and `cindy-*.db-wal` files.
  Electron cache churn does not invalidate the index.

## Source map

| Topic | Location |
|---|---|
| Profile and session discovery | `cindy.go` (`ScanCindy`, `cindyTranscript`, `cindyMessageSizes`) |
| Messages-mirror fallback | `cindy.go` (`cindyMessageSizes`), `transcript_cindy_db.go` (`parseCindyDBTranscript`) |
| Messages-mirror usage | `usage_cindy.go` (`scanCindyMirrorUsage`) |
| Store-signature inputs | `registry.go` (`agentStoreSignatureFor`) |
| Claude path candidates | `cindy.go` (`cindyClaudeTranscript`) |
| Engine-specific transcript dispatch | `transcript.go` (`parseCindyTranscript`) |
| Engine-specific usage dispatch | `usage_cindy.go` (`scanCindySessionUsage`) |
| Shared usage implementations | `usage_pi.go`, `usage_codex.go`, `usage_claude.go` |
| Indexed format persistence | `index.go` (`querySessions`, `replaceAgentSessions`) |
