# Saker fork of cyber-harness

Saker uses the Hub and scan node from the `saker/fixes` branch of
[kksty/cyber-harness](https://github.com/kksty/cyber-harness). Upstream lives at
[chainreactors/cyber-harness](https://github.com/chainreactors/cyber-harness).

## Maintenance map

The Saker build uses the Hub and scan executables from this checkout.
The scan distribution owns the session and extension graph in
[`profile.go`](cmd/cyber-scan/profile.go) and [`extensions.go`](cmd/cyber-scan/extensions.go).
The embedded [Go kit](pkg/harness/harness.go) has its own configuration.
Changing that configuration alone does not change the scan executable.

| Question | Start here |
| --- | --- |
| Which code is included locally or published? | [Sync upstream](#sync-upstream) |
| Which contracts differ from upstream? | [Local patches](#local-patches), identified by stable numbers |
| What changed during previous merges? | [Merge history](#merge-history) and [superseded patches](#superseded-patches) |
| How do I verify the checkout and identify a build? | [Tests](#tests) and [build and deploy](#build-and-deploy) |

## Sync upstream

Compare the local `saker/fixes` branch with both `upstream/master` and
`origin/saker/fixes`. Tracking refs reflect the last fetch. A published
branch can lack local fixes even when its name matches the checkout.

```sh
git status -sb
git rev-list --left-right --count upstream/master...saker/fixes
git rev-list --left-right --count origin/saker/fixes...saker/fixes
git cherry upstream/master saker/fixes
```

For each conflict, compare both parents with the merge result and run the
affected contract tests. Record replaced patches under [Superseded patches](#superseded-patches).
From the Saker checkout, check generated AOP files against this exact source
tree with `go run ./cmd/saker-gate -check-aop-protos -harness-dir ../cyber-harness`.
A skipped check leaves compatibility unverified.

## Merge history

### 2026-12-26 — upstream `8eedbcf8` (current)

Upstream `master` at `8eedbcf8` is 18 commits and 144 files
(+17,498 / -1,835) ahead of the common ancestor `9b0d42a6`. Before this merge
`saker/fixes` was `d34b109f`, 90 commits ahead of that ancestor. The merge ran
on `integrate/upstream-8eedbcf8`: merge commit `00457475` and adaptation commit
`84cf92e3` (local branch head at the time of this note; `origin/saker/fixes`
still points at the old published head).

The merge produced 19 conflicted files and 42 conflict blocks. All conflicting
files took the upstream execution architecture as their base; old per-tool
`Base.ResolvePaths`/Playwright `resolvePath` patches, the embedded-shell prompt
and test copy, and the old curl `createFile` helper were not restored. Follow-up
work restored only the capabilities that upstream does not provide, at the new
execution boundary:

- Per-turn `ToolEnv` and `CYBER_INVOCATION_SESSION/TURN/CALL` are injected when a
  native-shell execution starts, so native shell, bridge/shim, local runner and
  background sessions receive the same environment; explicit `Options.Env`
  still wins. Concurrent invocations keep independent values.
- `exts/prompt` keeps the session-stable `Session Started` time and the
  `## Constraints` compaction section; the Windows/native-shell wording comes
  from upstream. Scanner prompt goldens were refreshed.
- `core/tool.RunCommand` keeps the Windows MSYS program-name mapping
  (`/c/...` → `C:\...`) without touching arguments.
- Curl keeps its `--tlsv1*` minimum-version switch and creates missing output
  parent directories in curl's own writers. `/dev/null` now maps to the host
  null device in `tools/toolargs`; `tools/toolargs.NewGoFlagsParser` shields
  Windows `/dev/...` values from go-flags option matching. Neutron restores
  parsed/compiled/dropped template coverage on both host and local-runner paths
  without polluting `-j`/`-o`.
- Guardrail BLOCK is preserved regardless of confidence; hybrid escalates
  low-confidence ALLOW/REVIEW to JEV; IOA schema compilation fails closed and
  the browser IOA store follows the hub DB basename (`--ioa-db` overrides); AOPWS
  treats a close-without-frame EOF (1006) as a read failure; evaluator retries
  follow typed errors, only output-limit truncation gets one budget escalation,
  and token usage merges through one counter/scalar-aware sink without the old
  `eval_model_hash`.
- `/resume` resolves a relative history path against the workspace without a
  static workspace-whitelist and no longer encodes the session id in text;
  `CommandResult.session_id` is the only continuation identity. AOP command
  replies still start with the historical receipt and then send the structured
  result on the same envelope.
- The benchmark role contract is selected by `CYBER_AGENT_ROLE`
  (`benchmark` default, `embedded` for a host that owns the contract), separate
  from `CYBER_EXCLUDE_TOOLS` (tool names only). `tools/contracteval` was removed
  from the release branch and remains on the `eval/contract` branch at
  `6927a99a`; `tools/terminal` tests use the upstream native-shell TestMain with
  the Windows POSIX PATH helper; `*.golden` and both read-contract snapshots are
  LF-pinned.

The numbered entries below are historical patch notes. Where an entry describes
an earlier stage (for example the embedded POSIX interpreter, per-tool path
resolvers, or excluding `benchmark` through `CYBER_EXCLUDE_TOOLS`), the current
behavior is the source tree and this 2026-12-26 section; do not reintroduce the
superseded form without new evidence.

On 2026-11-24, upstream `master` at `585d8643` was an ancestor of the
published fork at `8f61e0d4`. The merge retained the upstream search extension
and the fork's OpenCode request routing. All 12 generated AOP files matched
the Saker checkout at `425e6175`.

On 2026-11-26, upstream `master` at `86c5acea` was merged into the published
fork. This sync carries a configuration-format breaking change (#205): the
harness no longer accepts the `extensions:` envelope, and every extension
section is a flat top-level key. The Hub's strict validator rejects sections it
does not declare, so a single file can no longer serve both processes: Saker now
writes the shared-only projection for the Hub and the full document for the scan
node. Conflict resolution kept both sides where they are independent:
`cmd/cyber-scan/config.go` keeps the fork's MCP section and the upstream
gateway/proxy fields; `extensions.go` keeps the upstream gateway bindings plus
the fork's `CYBER_EXCLUDE_TOOLS` subagent gate; `docs/configuration.md` was
rebuilt from the upstream text with the fork's guardrail sections adapted to
flat sections. The upstream renames were applied to the fork's own code and
tests (`tools/mcp.ServerConfig` → `tools/mcp.Config`, `terminal.BashExecOptions`
→ `terminal.Options`). Merging into `saker/fixes` used the standard
merge + fast-forward flow; all 12 generated AOP files still matched the Saker
checkout.

On 2026-12-12, upstream `master` at `9b0d42a6` was merged into `saker/fixes`
(the fork was 61 commits ahead and 8 behind at the time). The eight upstream
commits are #210 (relay data-plane SDK and gateway-gated skill), #214 (relay
web-fetch guardrails), #217 (playwright drag-by/bounding-box), #218 (curl
retry flags), #219 (terminal handler drain and interpreter panic recovery),
#220 (aopws slow-link keepalive), #221 (host extension points: external
command runner, EnvComplete, flow store, node OpenNamespaces) and #222
(scanner files per execution). Conflicts: gogo/spray took upstream's
per-execution resolution and the fork's duplicate normalizers were dropped
(patch 6); core/tool combines upstream `EnvComplete`/`ExternalCommandRunner`
with the fork's POSIX drive-letter lookup; aopws combines upstream fragmented
writes/pong deadlines with the fork's close-frame reason; curl combines
upstream retry and dump-header append with the fork's parent-directory/DevNull
resolver and TLS floor; katana keeps the fork's per-invocation resolver plus
upstream's root-sandbox switch; `cmd/cyber-scan` keeps the relay extension and
the fork's `CYBER_EXCLUDE_TOOLS` composition. `go build ./...` and the affected
package tests passed; all 15 generated AOP files still matched the Saker
checkout (fingerprint `5eebdca2`).

## Local patches

Numbers are stable identifiers used by commits and history; entries marked
"Removed" point at [Superseded patches](#superseded-patches). This catalogue
predates the 2026-12-26 upstream sync; see the latest merge entry above for
which capabilities moved to the new execution boundary or were superseded.

1. **`fix(session): deliver continued turn input to the inbox`**
   `agent/session/session.go`.
   A `Continue` turn called `agent.Continue` without pushing its new user
   message into the mailbox. `validateContinue` then rejected the turn with
   `cannot continue from message role: assistant` whenever the previous turn
   ended on an assistant message (every steer after a cancelled run).

2. **`feat(usage): report the resolved context_window with token usage`**
   `agent/retry.go`, `agent/loop.go`, `agent/loop_test.go`.
   The model window is resolved inside the agent (`ModelContextWindow`) but a
   control plane only saw `context_tokens`, so Saker duplicated the model table
   to place its 85% handoff line (D80) — wrong for any model whose real window
   differs from the profile fallback. `usage.detail.context_window` now carries
   the resolved window, and the transcript keeps it scalar instead of summing it
   with the additive detail counters.

3. **`feat(session): per-session working directory`**
   `agent/session/protocol.go`, `agent/session/session.go`, `agent/session/workdir_test.go`,
   `agent/types.go`, `agent/loop.go`, `agent/workdir_test.go`, `tools/files/*`,
   `tools/playwright/*`, `core/tool` (no change needed; tools already read
   `operation.WorkDirFromContext`).
   Upstream AOP has no session working directory: `OpenSessionRequest` has no
   work-dir field and one agent process serves every run, so tools resolve
   relative paths against the agent's process directory. Saker sends a work-dir
   extension on `OpenSessionRequest` (`type.googleapis.com/saker.WorkDir`,
   JSON `{"work_dir":"<absolute path>"}`); the agent stores it per session
   (`SessionOptions.WorkDir` → `agent.Config.WorkDir`), puts it in each tool
   invocation's `operation.Invocation.WorkDir`, and the files/playwright tools
   resolve their relative input/output paths against it. The `os.Root` boundary
   stays the agent's configured directory: a workspace outside it is refused.
   Empty/absent extension keeps the old behavior, so old control planes and new
   agents stay compatible. Tests: `go test ./agent ./agent/session ./tools/files ./tools/playwright`.

4. **`fix(provider): activate a slow but working endpoint`**
   `agent/provider/state.go`, `agent/provider/state_test.go`.
   The probe that decides whether a configured endpoint becomes this node's
   provider used a hard-coded 5s timeout. A gateway whose first token takes
   3-7s is usable but failed that probe; the caller treated the reload as
   rejected, discarded the candidate, and kept the provider-disabled profile —
   every session then failed with `agent provider is nil`, and the control
   plane's readiness gate (agent present but no provider/model) never passed.
   Activation (`Reload`) now uses the full request probe budget
   (`llmProbeTimeout`, 30s); the fast 5s probe remains for live `Update`
   replacement, where failing keeps the previous client. The probe helper takes
   an explicit timeout so the two paths cannot drift apart again.
   Test: `go test ./agent/provider -run TestReloadKeepsAProviderWhoseEndpointIsSlowToAnswer`.

5. **`feat(aiscan): exclude agent tools via CYBER_EXCLUDE_TOOLS`**
   `cmd/aiscan/*`.
   The harness always installs the native `subagent` tool once a session
   configuration exists; `--tools` only selects search/browser/record and
   `--no-agent` removes the whole agent. A subagent child session is created
   outside the embedding host's record, so at the time of this patch Saker
   started every host with `CYBER_EXCLUDE_TOOLS=subagent`. The variable is an
   exclusion list owned by the host process, not a prompt rule.
   Superseded 2026-12-03: an embedded host that projects child sessions and
   their usage onto the parent run can hand executors the tool (Saker now
   excludes only `benchmark`; see Local patch 22 and Saker `hostEnv`). There is
   no `--allow-native-subagent` flag; the host environment is the only switch.
   Tests: `go test ./cmd/aiscan`.

6. **Native command invocation directories** (2026-11-06, Saker D127)
   The control plane and shell already pass the per-session working directory
   into Execution.Dir. Scanner commands instead resolved file flags against
   their shared startup Base.WorkDir, so a shell-created case/raw directory
   existed while gogo wrote relative to the host root. `toolargs.Base.ResolvePaths`
   now resolves against the execution directory, then the invocation context,
   then the startup default; katana, neutron, proton, scan and zombie use that
   boundary, and the existing path normalizers in gogo/katana are gone.
   Upstream #222 (merged 2026-12-12) implements the same per-execution rule for
   gogo and spray as `Base.ExecutionDir` + the upstream `normalizeArgs` /
   `ResolveRelativePaths`; the fork adopted that implementation for those two
   commands and the fork's own gogo/spray `ResolvePaths` calls are removed. The
   shared resolver stays because upstream does not cover the other five
   commands and Saker's per-session workdir contract needs them.
   No process-wide chdir or mutation of the shared command is used.
   Explicit native file arguments follow the command's shell directory,
   including after cd. This does not rewrite scanner-internal default config
   or scratch paths, and does not create missing output parent directories.
   A foreground proton with empty stdin reports missing input rather than
   a successful no-findings scan; explicit empty files remain valid input.
   Tests: actual gogo through shell and registry, loopback-only input/output,
   shell cd, resolution precedence and concurrent calls (`tools/toolargs`);
   existing command and terminal regressions. The gogo directory regression
   fails on the previous binding and passes on the new one. Rollback: restore
   the previous checkout and rebuild the executor; no user data migration is
   performed.

7. **Null device arguments and environment contracts** (2026-11-06, Saker D129)
   Touch passed `/dev/null` to the built-in curl output flag on Windows.
   The terminal tool now runs the host's native shell; the shared path layer in
   `tools/toolargs` maps the POSIX null device to the host null device for
   inputs and outputs, and curl creates missing output parent directories in
   its own writers. Loopback HTTP regressions cover body/header/trace discard
   with write-out. Native shell descriptions identify the host OS/architecture;
   file schemas identify execution-relative paths. Arsenal knowledge
   distinguishes host artifacts, the file-service root and WSL environments.
   No distribution name, forced installation or attack workflow is introduced.
   Tests: tools/curl, tools/terminal, tools/files, tools/arsenal, exts/skills.
   Rollback: restore the prior fork revision and rebuild the executor; no data
   migration or system configuration change is involved.

8. **Externally scheduled AOP mailboxes** (2026-11-06, Saker D129)
   Idle native sessions can start automatic model turns on peer/background
   input. A control plane owns tracked turn admission and pause, so its
   existing workspace extension now forwards the runtime's SingleTask option.
   This is opt-in; standalone sessions retain native automatic behavior.
   SingleTask already disables mailbox-triggered scheduling, while explicit
   RunTurn continuation and active mailbox admission remain available. Preserve
   the policy through native clear/compact/resume session rotation as well.
   No tools are removed and no model, strategy or fee policy is introduced.
   Tests: AOP extension -> runtime -> idle delivery -> explicit execution,
   repeated manual turns, rotation, active delivery, and the existing native
   automatic-session tests. Saker observes new directed commander messages
   and wakes its own paused-aware scheduler; historical replay never does.
   Rollback requires rebuilding both executables from matching revisions;
   there is no user-data migration.

9. **`fix(provider): fail fast on quota-exhausted 429`** (2026-11-11, Saker D67/D95)
   `agent/provider/errors.go`, `agent/provider/types.go`, `agent/retry.go`,
   tests in `agent/retry_test.go` and `agent/provider/errors_test.go`.
   A gateway may report an exhausted account as HTTP 429 (WorkBuddy answers
   `{"error":{"type":"insufficient_quota",...}}` with `Retry-After: 60`). The
   retry loop treated every 429 as transient and retried for ~9 minutes, so the
   control plane saw only `status llm_request` events: runs neither failed nor
   paused, and credential rotation/fallback could not trigger. `APIError`
   `IsRetryable` now returns false for a 429 whose body carries quota/billing
   markers (OpenAI `insufficient_quota`, `insufficient balance`, Chinese
   `额度已用尽` / `余额不足`, …); a plain rate-limit 429 still retries, and
   plain/wrapped errors go through the same text check. The vendor body still
   reaches the control plane, which classifies it as quota and pauses or switches
   per D67/D95. Tests: quota 429 call count == 1 with the body preserved, plain
   429 still retryable, provider classification table.

10. **OpenCode Go conversation routing** (2026-11-12, Saker D149)
    OpenCode Go uses `https://opencode.ai/inference/go/openai/v1` and expects
    a stable `x-opencode-session` plus the client's own User-Agent. The existing
    OpenAI adapter only set Authorization; Saker's AOP request has no vendor
    HTTP-header injection contract, so this fix belongs at the provider boundary.
    The OpenAI adapter now binds headers per request for non-streaming, SSE,
    catalogue and auxiliary requests. The exact HTTPS opencode.ai hostname is
    checked; metered and subscription URL prefixes are preserved. Pasted full
    chat endpoints are normalized without duplicating the suffix.

    Logical model conversation identity survives physical session rotations;
    event SessionID and existing prompt_cache_key semantics are unchanged.
    Agent runs bind the logical identity into context for auxiliary model calls;
    independent child tasks reset it. Requests without an owning conversation
    use a provider-local auxiliary identity. Shared providers never mutate a
    global current-session header.

    Tests: `go test ./agent ./agent/session ./agent/provider`, `go vet ./agent/...`;
    targeted cases cover concurrent conversations, SSE, auxiliary context,
    hostname boundaries, cache-key preservation and compaction rotation.
    `CYBER_TEST_OPENCODE_KEY` explicitly opts into `TestOpenCodeLiveChatAndStream`;
    it is skipped by default and never saves the key. Actual Go non-streaming
    and streaming requests passed during Saker's review.
    Rollback: retain the previous executable and rebuild without this patch;
    no schema, stored credentials or project data are migrated. The same
    OpenCode patch was validated on `codex/opencode-session` and this rebased
    `codex/upstream-sync-20261112` worktree. Publication consolidates the #200
    base and test-fixture corrections into the sole maintained patch branch,
    `saker/fixes`, using the checked remote-tip lease described above.

11. **Scanner test resource and Windows manifest alignment** (2026-11-12)
    Test-only changes in `tools/scan/main_test.go`,
    `tools/scan/engine/main_test.go`, `tools/scan/command_test.go` and
    `cmd/aiscan/manifest_test.go`. Both scan test binaries initialize resources
    through the host's existing `InitWithOptions` and close the engines after
    the suite. Worker counts and local dictionary/crawl/Host assertions stay
    intact; JS/URL extraction rules must be installed before crawling. The
    manifest assertion accepts the complete Windows tag set without only
    `netgo`, preserving the native DNS build policy and exact matching for
    every other tag. Missing sqlite and unexpected tags are still rejected.
    Tests pass for default, production full, and netgo full scan compositions,
    shuffled/repeated scan execution, the complete production full aiscan
    suite and focused manifest checks. No scanner/dependency runtime behavior
    is changed; missing crawl resources still need validation in the dependency.

12. **Session-stable system prompt for prefix caching** (2026-11-15, Saker cache audit)
    `agent/session/runtime.go`, `agent/session/dependencies.go`,
    `exts/prompt/defaults.go`, `agent/session/prompt_test.go`.
    `resolveSystemPrompt` used `time.Now()` for the Environment `Current Time`
    field at the start of every run. A long-lived commander session therefore
    rebuilt a different system prompt on every wake, and the provider's prefix
    cache missed the entire history (first request of wake 2: 86k input,
    cache_read 0; subsequent requests in the same run hit 90%+ because the
    system was resolved once). The system now carries `Session Started`
    (Runtime creation time), and Saker injects the current time in the new
    user turn, after the stable prefix. Test:
    `go test ./agent/session -run TestSystemPromptTimeIsSessionStable`.
    Rollback: restore the prior fork revision and rebuild the executor; no
    session data or ledger migration is involved.

13. **Removed 2026-12-12 — see [Superseded patches](#superseded-patches).**

14. **Isolate configuration-precedence tests from operator state** (2026-11-16)
    `pkg/config/loader_test.go`.
    Changing only the working directory still overlays the real user
    `~/.cyber/cyber.yaml`. Environment fallback tests therefore inherited an
    active profile, failed on developer machines, and could print operator
    credentials in assertion output. Reuse the existing `isolatedContext`
    fixture for project, home, executable and environment discovery; supply
    only each test's synthetic environment through `Context.LookupEnv`.
    `TestFullPriorityChain` had the same leak through `LoadAndApplyConfig` and
    now uses the same fixture; the caller-owned provider metadata that used to
    make that test pass (see Superseded patches) is no longer accepted by the
    strict config parser.
    No provider selection or runtime configuration behavior changes. Tests:
    `go test ./pkg/config ./agent/session -count=1`.
    Rollback: restore the previous `pkg/config/loader_test.go`; no executable
    rebuild, configuration change or project migration is required.

15. **`feat(session): accept the control plane's evaluator goal on RunTurn`**
    (2026-11-18, Saker evaluator goal contract)
    `agent/session/protocol.go`, `agent/session/session.go`,
    `agent/session/run_goal_test.go`.
    Root cause: the evaluator always derived its goal from the turn input text
    (`evaluator.NewLoopConfigWithInput` uses `provider.MessageText(input)`). That
    is right for a standalone agent, but a control plane that owns the intent
    has a short goal and an acceptance criterion that are separate from the
    executor's brief. Making the goal part of the prompt would leak the
    evaluator's instructions to the executor and let the evaluator judge the
    executor's own wording. `RunTurnRequest` now accepts the fork extension
    `type.googleapis.com/saker.RunGoal` with JSON
    `{"goal":"...","eval_rounds":"..."}`; `RunAOPTurn` carries it into
    `RunInput.EvalGoal` (and `EvalRounds` when the extension supplies pacing,
    overriding `AgentRunOptions.eval_rounds`). `session.go`'s eval branch uses
    that goal as `EvalLoopConfig.Goal` only when eval criteria is non-empty;
    `InitialInput` stays the turn message. An absent extension keeps the old
    input-derived goal and default 20-round ceiling exactly. `eval_rounds`
    additionally accepts a JSON number so a producer that models rounds as a
    count still delivers the goal.
    Tests: `go test ./agent/session -run 'TestTurnRunGoalExtension|TestRunAOPTurnRunGoalShapesEvaluatorGoal'`.
    The integration case drives `RunAOPTurn` through the real prompt resolver
    with a scripted provider and asserts both halves of the contract: the
    executor still receives the message, the evaluator receives the extension
    goal and ceiling, and the no-extension case keeps the input-derived goal and
    default ceiling.
    Rollback: remove the extension parsing/`RunInput.EvalGoal` override and
    rebuild the executor; old control planes never send the extension, so no
    data or ledger migration is involved.

16. **Disable the recap worker in the reference scan profile** (2026-11-18)
    `cmd/cyber-scan/profile.go`.
    Root cause: `exts/recap` installs a worker that summarizes on every
    `TurnEnded` event with an extra model call (`agent/recap/model.go`, max 256
    tokens). That call's usage is not reported in the turn's token usage, so a
    control plane that accounts per-run spend and pauses/exhausts on quota
    silently undercounts it. Saker reviews work through its decision log and
    handoff receipts, not through recaps, so the reference scan profile no
    longer appends `recapext.New()` and the import is gone. The `exts/recap`
    package itself is unchanged, so embedders that want recaps can still
    compose it explicitly.
    Tests: `go test ./cmd/cyber-scan -run TestProfileDoesNotLinkRecapWorker`
    pins that the reference binary no longer links the recap package;
    `go test ./cmd/cyber-scan` and `go build ./...` cover the profile itself.
    Rollback: re-add the `recapext` import and `recapext.New()` to the session
    extension list in `cmd/cyber-scan/profile.go`; no configuration or stored
    data is affected.

17. **Declare external MCP servers as operator configuration** (2026-11-18)
    `exts/mcp/config.go`, `exts/mcp/config_test.go`,
    `cmd/cyber-scan/{config.go,extensions.go,ioa_composition.go,config_test.go,mcp_test.go}`.
    Root cause: `exts/mcp` could expose MCP servers as native bash commands, but
    the reference distribution had no `mcp` configuration section and never
    composed the extension, so an operator had no way to enable it. MCP servers
    are per-deployment configuration, not a distribution capability. `exts/mcp`
    now declares config section `mcp` (json `mcpServers`, the same schema as MCP
    JSON config files), plus `Declare` for validation/`--init`/settings and
    `ReadConfig`; the cyber-scan composition root declares the section, reads it
    and appends the extension only when at least one server is configured. An
    absent/empty section leaves the extension graph identical to a build without
    MCP. The Hub uses its own profile-neutral declaration graph, so its build
    and configuration schema are unchanged; per-host config files must still
    keep host-specific sections out of the Hub's file.
    Tests: `go test ./exts/mcp ./cmd/cyber-scan -run 'TestConfiguration|TestExtensionsInstallMCPOnlyWhenServersAreConfigured|TestApplicationConfig'`.
    The config test pins raw and resolved decoding to the same server map and
    rejects unknown server fields; the composition test pins install-on-
    non-empty-only.
    Rollback: remove the `mcp` declaration/read and the composition append, and
    rebuild the executor; servers are external processes, so no data is
    migrated.

18. **Pluggable guardrail judges: Policy, LLM, hybrid, shadow and scope**
    (2026-11-18, Saker P4-I guardrail judge)
    `exts/guardrail/{policy.go,policy_llm.go,policy_hybrid.go,runtime.go,extension.go,jev.go}`,
    `exts/guardrail/{admission_test.go,policy_llm_test.go,policy_hybrid_test.go,extension_config_test.go}`,
    `cmd/cyber-scan/{profile.go,guardrail_provider_test.go}`,
    `docs/configuration.md`, `docs/user/tools.md`.
    Root cause: guardrail's only judge was JEV and its stages were two bare
    function fields in `runtime.go`. The reference deployment needed a cheap
    OpenAI-compatible judge, a hybrid that escalates only uncertain cases to
    JEV, and a way to trial a judge without changing admission behavior
    (shadow) or to limit judgment by tool name (scope) and to fail explicitly
    (on_error). There was no shared abstraction, so any LLM code would have
    leaked into the JEV/runtime path.
    Shape: `Policy` (`Check`/`Confirm`) in `policy.go`; `jevPolicy` implements
    it (existing `check`/`confirm` methods remain, so `provider=jev` decisions
    are unchanged); `runtime.Admit` invokes only `Policy` and keeps the legacy
    function seam for the disabled provider. `policy_llm.go` is an
    OpenAI-compatible `/chat/completions` judge (temperature 0, max_tokens 128,
    non-streaming, 3s default timeout, semaphore 8, robust three-way parser
    accepting case/code fences/extra text/JSON confidence, redirects not
    followed) whose failures map to `on_error` (`allow`/`review` default/
    `block`) instead of surfacing provider errors; an on_error decision is
    marked with negative confidence and hybrid keeps it final.
    `policy_hybrid.go` escalates
    a LLM `REVIEW` or a low-confidence (`<0.7`) `ALLOW` to JEV and maps JEV
    `record`/`block`/`review` straight through; both stages are injected
    `Policy` values so unit tests never need a real JEV. New `guardrail` fields
    (`scope`, `allow_prefixes` safe-mode-only, `on_error`, `timeout`,
    `concurrency`, `shadow`, `llm.{base_url,model,api_key,temperature,max_tokens}`)
    are decoded/validated with readable Chinese reasons; JEV config fields are
    untouched. Admit order: scope filter (unmatched calls are not judged and
    emit no event) → Check/Confirm → emit the existing Decision/Review events →
    shadow (record and always allow) → safe-mode literal command-prefix
    allowlist → existing auto/safe handling. `on_error=allow` logs a WARN at
    load. `cmd/cyber-scan` constructs the shared JEV client for
    `provider=jev|hybrid` (or `jev.mode!=off`); `provider=llm` needs no JEV
    client or credentials. When the JEV response carries usage, guardrail
    publishes an AOP usage event (`Emitter=guardrail`) with the real tokens and
    never fabricates accounting when usage is missing.
    Judge accounting: the LLM judge previously reported no usage even though an
    OpenAI-compatible response carries a `usage` block, so referee token cost was
    invisible to the ledger for `provider=llm` and for the LLM stage of
    `provider=hybrid`. `policy_llm.go` now parses
    `prompt_tokens`/`completion_tokens`/`total_tokens` (plus
    `prompt_tokens_details.cached_tokens` and top-level cache counters when a
    gateway reports them) into `aop.TokenUsage` and publishes it through the
    injected reporter as an AOP usage event with `Emitter=guardrail-llm`. JEV
    keeps `Emitter=guardrail` (old-control-plane compatible), so the ledger
    classifies both as referee cost while separating the vendors. Hybrid
    publishes one event per stage and never merges them: one `guardrail-llm`
    event for its LLM request and, only when it actually escalates, one
    `guardrail` event for JEV. A missing usage block, a failed or unparsable
    judgment, and caller cancellation emit nothing; absent counters stay zero
    instead of being summed or estimated (the usage block is parsed separately
    from the verdict so malformed accounting cannot turn a completed judgment
    into a provider failure).
    Semantics amendment (2026-11-18, P6-M "uncertain means allow"): the LLM
    prompt was reduced from three options to `ALLOW` / `BLOCK: reason` only -
    default allow, and anything the judge cannot establish from the invocation
    itself is `ALLOW` (record); only clear and hard-to-recover damage to
    availability, data integrity or system configuration is `BLOCK`. `REVIEW`
    is no longer requested, but the parser keeps it for abnormal model output.
    Mapping now implements uncertainty-is-allow: an explicit `confidence` below
    0.7 maps to `ALLOW` regardless of the reported token; `REVIEW` without a
    confidence (or with a low one) also maps to `ALLOW`; an explicit `BLOCK`
    without a low-confidence signal stays `BLOCK`; only a high-confidence
    `REVIEW` is preserved (auto intercepts it, safe asks a human). Hybrid
    therefore escalates only an explicit `REVIEW`; a low-confidence ALLOW never
    triggers JEV. `on_error` is unchanged (default `review`): transport
    failures, timeouts, non-200 and unparsable answers are not silently
    allowed, and the configuration table distinguishes "uncertain => ALLOW"
    from "failure => on_error". JEV stays the harness-native implementation and
    is untouched in this amendment: no `jev.go` judgment or two-stage changes,
    hybrid only calls the existing `Policy`.
    Tests:
    `go build ./...`; `go vet ./exts/guardrail/... ./cmd/cyber-scan/...`;
    `go test ./exts/guardrail ./cmd/cyber-scan -count=1 -timeout 10m` covers a
    fake OpenAI server (ALLOW/BLOCK, abnormal REVIEW compatibility,
    uncertainty/confidence mapping, timeout/status/parse failures,
    three on_error states, concurrency cap, cancellation, redirect, oversized
    evidence), scope/shadow/allow_prefixes admission, hybrid escalation with
    two injected fake policies, provider enumeration, the LLM provider without
    a JEV capability, the hybrid credential gate, and JEV/LLM/hybrid usage
    reporting (fields, emitters, missing usage, failure/cancellation).
    Rollback: delete `policy_llm.go`/`policy_hybrid.go`, restore the
    `Policy`-free `runtime.go`/`extension.go` from the previous fork revision
    and rebuild; configuration with only the old fields stays valid, so no
    stored configuration or data migration is involved. For the accounting
    part alone, drop the LLM reporter assignment and the `usage` parsing and
    keep JEV's `usageReporter(stream, "guardrail")`; the extra usage events
    carry no persisted state.

19. **`docs(neutron): state the template-set default in the quick reference`**
    (2026-11-20, Saker duplicate-submission cleanup)
    `tools/neutron/neutron.go`, `tools/neutron/neutron_test.go`.
    Root cause: `QuickReference()` listed `-t <path>` as "Extra template file or
    directory" and said nothing about the default, while the engine treats a `-t`
    load as the whole template set (`RestrictToTemplates` is set whenever
    templates were loaded). A control plane that has to know which templates run
    therefore restated the flag and its default inside its own dispatch prompt,
    creating a second copy of the tool contract that drifts as soon as either
    side changes. The quick reference now states that the given templates
    replace the built-in set and that omitting `-t` means the built-in set only;
    the example commands, the flags and the selection behavior are unchanged.
    Test: `go test ./tools/neutron -count=1`. The new
    `TestQuickReferenceStatesTemplateSetDefault` fails if that sentence is
    removed; the existing `TestUsageIsGeneratedFromNeutronFlags` flag assertions
    are kept.
    Rollback: restore the previous fork revision and rebuild the executor. This
    is quick-reference text only, so no session data, configuration or ledger
    migration is involved.

20. **Give the Windows native-shell tests the host's coreutils PATH**
    (2026-11-26; updated 2026-12-26 for the upstream test entrypoint)
    `tools/terminal/posix_path_test.go`, `tools/terminal/bridge_local_test.go`,
    `tools/terminal/bash_syntax_test.go`.
    The upstream native-shell TestMain calls `ensurePOSIXOnPath` on Windows so
    `requirePOSIXShell` checks the Git/MSYS2 coreutils it invokes (`cat`, `wc`,
    `sleep`), prepending the git-on-PATH sibling, Program Files,
    `%LOCALAPPDATA%\Programs\Git`, scoop and MSYS2 candidates. The helper
    skips with an install hint when none is found. Tests:
    `go test ./tools/terminal -count=1`. Test-only; non-Windows hosts have the
    utilities on PATH already.

21. **`feat(scanner): select the embedded role contract via
    CYBER_AGENT_ROLE=embedded`** (2026-12-01; role split 2026-12-26)
    `exts/scanner/prompt_cyber.go`, `exts/scanner/extension.go`,
    `exts/scanner/skills/skills.go`, `.gitattributes`,
    `exts/scanner/skills/cyber/SKILL.md`,
    `exts/scanner/skills/cyber-assessment.md` (new),
    `exts/scanner/testdata/cyber_skill_original.golden` (new),
    `exts/scanner/{prompt_cyber_test.go,commands_test.go}`,
    `exts/scanner/skills/skills_test.go`,
    `cmd/cyber-scan/{extensions.go,exclude_tools.go,exclude_tools_test.go}`.
    Root cause: `cmd/cyber-scan` is the benchmark distribution, so Saker's scan
    node sessions inherited the benchmark role contract — the main-prompt
    benchmark identity with `## Authorization Context` and `## Key Principles`
    (`cyberPromptContribution`), the cyber skill's `## Report Generation`,
    `## Verification Standard` and `## Evidence & Findings` assessment sections
    (with the `{{findings_path}}` placeholder), and the OKF reporting extension
    (`okf.markdown` prompt section, `okf` command, reference bundle). An
    embedded host that owns the ledger supplies its own role contract and
    reports findings through its own interface, so those sections conflict with
    it. `CYBER_AGENT_ROLE=embedded` selects the embedded role: the
    scanner extension is built by the new `NewTools` constructor, which
    registers the tool prompt contribution (`scanner.commands`: pseudo-command
    section on the main prompt; the full worker document — identity,
    environment, tools, commands, skills, loaded skills, constraints — on
    `scan.ScannerSystemTarget`) and the tools-mode skill bundle, and the OKF
    extension is not appended. The default composition registers the tool
    contribution first and `cyberPromptContribution` (benchmark contract)
    second; `Document.After` re-inserts authorization/principles at the
    original positions, so unset behaves byte-identically. The cyber skill
    document is split into the tools-only `SKILL.md` plus
    `cyber-assessment.md` (three sections verbatim); benchmark mode
    reassembles the original bytes for every read path (bundle `ReadVirtual`
    and the files mount), tools mode serves only `SKILL.md`; `okf/`,
    `reference/` and `scan/` stay readable in both modes. Commands, file
    mounts, scanner subagent definitions, worker model wiring, the
    availability table and every other extension are unchanged. `.gitattributes`
    pins `*.md text eol=lf`: `go:embed` embeds the working-tree bytes and the
    skill splicing runs on `\n` section boundaries, so a CRLF checkout without
    the rule would miss every boundary and fail the scanner extension load on
    the default distribution too. The snapshot lives outside the embedded tree
    as `exts/scanner/testdata/cyber_skill_original.golden` (pinned LF by the
    existing `*.golden` rule), and
    `TestEmbeddedSkillDocumentsHaveNoCarriageReturns` fails on a CRLF checkout
    instead of letting the load break. The assessment document sits outside
    the mounted `cyber/` and `scan/` directories, so neither mode exposes it
    and the `cyber/` listing matches the pre-split distribution.
    Tests: `go test ./exts/scanner/... ./cmd/cyber-scan -count=1` with the scan
    node tags (`forceposix emptytemplates noembed osusergo netgo sqlite`,
    `CGO_ENABLED=0`). `TestCyberPromptMatchesGolden` pins both prompts to the
    pre-split goldens (T1); `TestToolsOnlyPromptOmitsBenchmarkContract` pins
    the tools-only prompt surface (T2); `TestCyberSkillDocumentMatchesGolden`
    and `TestToolsBundleServesToolsOnlyDocument` pin the skill bytes and the
    tools-only body without `{{findings_path}}` (T3);
    `TestEmbeddedSkillDocumentsHaveNoCarriageReturns` fails on a CRLF checkout
    missing the `*.md` attribute rule;
    `TestEmbeddedAgentRoleRemovesOKFAndBenchmarkContract` pins the composition
    root with the role selected and rejected unknown values (T4).
    `CYBER_EXCLUDE_TOOLS` is again only a tool-name list (subagent, ioa,
    sakerread); `benchmark` there is not a recognized contract switch.
    Rollback: leave `CYBER_AGENT_ROLE` unset (benchmark default) or set
    `benchmark`; no stored data is involved.

22. **`docs(subagent): state the mode boundaries in the tool description`**
    (2026-12-03, Saker embedded-host delegation)
    `agent/subagent/sessionexec/{tool.go,tool_description_test.go}`.
    Root cause: the `subagent` tool description is the only model-visible text
    describing the three modes. It listed "sync/async/fork" but not what each
    mode's context carries, how a background result comes back, or that a child
    session is owned by the parent. An embedded host (Saker) hands executors
    this tool on demand so noisy local probes, branch attempts from an
    established footing and parallel background recon stay out of the main
    context; without the boundary words the model cannot choose a mode, and the
    host's prompt would have to restate harness mechanics, which the
    "tools own their docs" rule forbids. The description now states: sync is
    foreground and returns in the call (timeout is sync-only); async is
    background and reports back later as a `subagent_completion` message; fork
    inherits the conversation to the last complete tool batch and cannot
    inherit a partial parallel batch; a child's final answer is the only
    result, it never writes the parent's record, and its session ends with the
    parent session. Anonymous children default to async; a registered name uses
    its catalog default.
    Tests: `go test ./agent/subagent/...`; the new
    `TestSubagentToolDescriptionNamesModesAndBoundaries` fails on the previous
    description (none of the boundary words are present).
    Rollback: restore the previous description string. Documentation only: no
    runtime behavior, tool schema or stored data changes.

23. **Removed 2026-12-12 — see [Superseded patches](#superseded-patches).**

24. **`fix(hub): persist the browser IOA store next to the hub database`**
    (2026-12-03, Saker message continuity)
    `cmd/cyber-harness/{main.go,main_test.go}`,
    `cmd/cyber-scan/{ioa.go,ioa_composition.go,ioa_serve_test.go,cli_test.go}`,
    `exts/ioa/server/{options.go,options_test.go}`,
    `tools/ioa/server/service_test.go`.
    Root cause: the hub built `ioaserver.NewBrowser` with `AccessKey` only, so
    `tools/ioa/server` fell back to `:memory:`; every hub restart lost IOA
    spaces, messages and per-recipient cursors, turning a restart into a silent
    message gap the operator could not see. `ioaDatabase` keeps the legacy
    `<dir>/ioa.db` for the default `cyber-harness.db`, derives
    `<base>.ioa.db` for other hub database basenames so two hubs in one
    directory do not share cursors, accepts `--ioa-db`, and keeps `:memory:`
    only for an explicitly in-memory one. The IOA server already supported `Database`;
    this patch closes the assembly gap. The standalone `cyber-scan ioa serve`
    had the same gap at the other entry point and now derives
    `<data-dir>/ioa.db` when nothing is configured (`--ioa-db` /
    `ioa.server.db` override it, `:memory:` keeps the in-memory relay); before
    this it always passed no `Database`, so a relay lost every space, message
    and cursor on restart.
    Tests: `go test ./cmd/cyber-harness ./cmd/cyber-scan ./tools/ioa/server ./exts/ioa/server`;
    `TestIOADatabaseFollowsTheHubDatabase` fails on the previous constructor for
    file-backed paths,
    `TestFileBackedStoreKeepsMessagesAcrossRestart` pins the store contract the
    wiring relies on, and `TestRunIOAServePersistsToTheDataDirectory` fails when
    the serve path passes no `Database` (no `<data-dir>/ioa.db` is created).
    Rollback: leave the database path empty on the hub (`--db` file-backed keeps
    the default) or set `:memory:` explicitly for a temporary standalone relay;
    no schema or stored data of other extensions changes.

25. **`feat(ioa): validate protocol message bodies on the shared write path`**
    (2026-12-03, Saker collaboration switch, 4.4 step 2)
    `tools/ioa/server/{service.go,service_test.go}`.
    Root cause: the owned IOA server accepted any message body. The
    checkpoint/handoff/swarm/team bodies are wire protocols with embedded JSON
    Schemas at `ioa://skills/<name>/schema.json`; a malformed body was stored
    and only failed (or was silently misread) at the next consumer. The server
    write path is shared by `ioa send` and the console bridge, so validation
    belongs there: a POST message whose `content_type` names an embedded skill
    is compiled against that schema (cached) and refused with 422 before it
    reaches the store; content types without an embedded schema (plain
    collaboration text, reviewer replies) pass through unchanged. Since
    2026-12-26 a missing schema and a schema that exists but cannot be read or
    compiled are distinct: the former passes as ordinary text, the latter fails
    closed with 500 and stores nothing. The refusal
    body matches the external server's `{"detail": ...}` shape.
    Tests: `go test ./tools/ioa/... ./exts/ioa/...`;
    `TestMessageWriteValidatesTheProtocolSchemaAtTheServer` fails on the
    previous server for the malformed checkpoint (it was stored, error nil).
    Rollback: drop the `ServeHTTP` validation call; no stored data, schema or
    client change.

26. **`feat(command): expose the rotating command's continuation as CommandResult.session_id`**
    (2026-12-03, Saker restart recovery)
    `proto/types/command.proto`, regenerated `core/types/command.pb.go` +
    `web/frontend/src/gen/types/command_pb.ts`,
    `agent/session/{session.go,commands.go,commands_test.go}`.
    `Session.Command` writes the session id into every result after the handler
    returns, and a rotating command has already rotated, so the value is the
    continuation. The 2026-12-26 sync removed the old text suffix
    (`（session=<id>）`) and the workspace path whitelist: `/resume` anchors a
    relative history path at the workspace and accepts any caller-supplied
    absolute path, like other session input. `CommandResult.session_id` is the
    only continuation identity. Tests:
    `go test ./agent/session -run TestResumeCommandUsesCallerHistoryAndReportsContinuation`
    (asserts the structured id and the absence of an id in text); Saker pins its side with
    `TestContinuationFromResultReadsTheStructuredField` and
    `TestNativeCommandAcceptsResultReply`.
    Rollback: drop the field from the proto and regenerate; revert the
    `Session.Command` wrapper and the test assertions. No stored data change.

27. **`docs(subagent): say where a background report lands and that a final
    answer waits for it`** (2026-12-11, Saker executor delegation)
    `agent/subagent/sessionexec/{tool.go,tool_description_test.go,subagent_final_answer_test.go}`,
    `agent/{inbox_wait.go,inbox_wait_description_test.go}`.
    Root cause: patch 22 named the three modes but not what a parent is while a
    background child runs. A background child registers as a producer on the
    parent's inbox, so `StandardLoop` holds a final answer until the child
    reports and reads the `subagent_completion` message at the next turn;
    `inbox_wait` waits on the whole inbox and returns for any message. Neither
    fact was model-visible. A Saker executor that did know to wait chose
    `inbox_wait`, a supervisor message ended the wait, and the supervisor —
    seeing only `last_tool=inbox_wait` — told it to stop waiting and wrap up
    while its async child was still working (Saker `r_ubdgfto`, 2026-12-11).
    The `subagent` description now says a background child's report enters the
    parent's context at its next turn, and that a final answer does not end the
    task while background children run, so a child needs no separate wait. The
    `inbox_wait` description now says it returns for any incoming message,
    whichever sender. Scope: async and fork share the path (`track` registers
    the producer for every non-sync child); sync returns in the call, registers
    no producer and queues no report, so the promise is worded for background
    children only. No sender filter is added to `inbox_wait`: a message from
    another sender is not something a wait should hide.
    Tests: `go test ./agent/subagent/...` and
    `go test ./agent -run TestInboxWait`. The new
    `TestFinalAnswerWaitsForBackgroundChildReport` runs async and fork with the
    child held until the parent is waiting at its final answer, then requires a
    third parent turn that carries the report;
    `TestSyncChildReturnsInlineAndLeavesNoBackgroundReport` pins the scope;
    `TestSubagentToolDescriptionStatesBackgroundReportsHoldAFinalAnswer` and
    `TestInboxWaitDescriptionSaysItReturnsForAnyMessage` fail on the previous
    strings.
    Rollback: restore the two description strings. Documentation only: no
    runtime behavior, tool schema or stored data changes. Saker's own side of
    the same incident (the board pulse carrying `session_activity`, the ledger
    hint waiting for an open child turn) lives in the Saker checkout.

28. **`fix(inbox): name the sender node as a node in the message envelope`**
    (2026-12-12, Saker executor addressing)
    `agent/inbox/{message.go,inbox_test.go}`.
    Root cause: `Metadata.Sender` is the IOA record's sender node id — the only
    production setter is the IOA collaboration extension — and nothing a reply
    can target. `renderContent` rendered it as `sender=`, which reads as a
    session address: a Saker executor copied it out of an incoming control
    plane message and sent its peer update there, so the record reached nobody
    (Saker `in_y6qvutd`, 2026-12-12; five dead letters across the Saker
    projects carried that hub's node id as their target). The attribute now
    renders as `sender_node=`. Its value is unchanged, `message_id` remains the
    reply handle, and the `[IOA source_session_id= target_session_id=]` line
    still carries the routable source session when the sender has one.
    Scope: the model-facing envelope only. The `Metadata` JSON tag stays
    `sender` and `exts/inbox` keeps reading the field as the reply node, so no
    stored or wire data changes. Saker's own side of the same failure — the
    roster naming its deliverable addresses, the skill stating that run ids and
    intent ids are not addresses — lives in the Saker checkout.
    Tests: `go test ./agent/inbox -run TestEnvelopeNamesTheSenderNodeAsANode`
    fails on the previous ` sender="` rendering; the gateway tests that pin the
    `<message origin=...>` prefix are unchanged.
    Rollback: restore the one attribute name. Prompt text only: no tool schema,
    protocol or stored data change.

29. **`fix(evaluator): log the answer shape when the verdict cannot be parsed`**
    (2026-12-12, Saker eval diagnostics)
    `agent/evaluator/{evaluator.go,verdict_diag_test.go}`.
    Root cause: the evaluator returns its judgement through one `verdict` tool
    call and caps the answer at 2048 tokens (`MaxTokens`). When the arguments
    are cut — or the model answers without the call — `call` returns
    `unmarshal verdict: ...` / `model did not call verdict tool`, the round is
    retried three times, and the run settles as `eval_error`. The only warning
    carried the parse error, so a truncated answer could not be separated from
    prose or a malformed call. Production had three runs end with
    `evaluate failed after 3 attempts: unmarshal verdict: unexpected end of
    JSON` while the executor's work was already in the ledger, and no answer to
    inspect; a token cap used up by reasoning is the leading hypothesis, not a
    measured cause. The failure path now logs the finish reason (when the
    provider reports one), the tool-argument byte count, the output token count
    and the answering model, and never the body (the trace may contain target
    data). This patch only records the shape; the recovery policy for a
    truncated answer is patch 34 (one output-budget escalation instead of three
    identical retries).
    Tests: `go test ./agent/evaluator -count=1`, including
    `TestTruncatedVerdictWarningNamesTheResponseShape` (truncated JSON: the
    warning names `finish_reason=length`, 8 argument bytes, 2048 output tokens
    and `routed-model`; raw arguments absent) and
    `TestMissingVerdictWarningCountsToolArguments` (no `verdict` call: counts
    every tool-call argument, reports absent usage as `unknown`).
    Rollback: remove the two `warnUnusableResponse` calls and the two helpers.
    Log output only: no request shape, retry schedule, tool schema or stored
    data change.

30. **`fix(evaluator): judge context occupancy against the session window`**
    (2026-12-12, Saker eval diagnostics)
    `agent/evaluator/{evaluator.go,loop.go}`,
    `agent/evaluator/context_window_test.go` (new).
    Root cause: `NewLoopConfigWithInput` built the evaluator without a context
    window, so `New` resolved one from the model table and fell back to
    `agent.DefaultContextWindow` (128000) for any name the table does not list.
    The evaluator prompt's `inherit_context` rule (>80% false, >50% normally
    false) was applied to that figure while the session ran with its configured
    1,000,000-token window. In Saker's logs nine runs each compacted once
    immediately after an evaluation round, at 5.7%-17.4% of the real window
    (median 12.4%); the judgement against 128000 read those as 45%-136%. The
    evaluator's request never reached the run log, so this could only be
    reconstructed from the compactions. `RunWithEval` now adopts
    `a.ContextWindow()` — the value the turn loop compacts against — when the
    evaluator was not given a window of its own; an explicitly configured
    evaluator window is left alone. Each `Evaluate` records one line with the
    judged token count, the window and the occupancy percentage (numbers only,
    never the trace). `inherit_context` thresholds, `MaxTokens`, retries and the
    request shape are unchanged.
    Tests: `go test ./agent/evaluator -count=1`, including
    `TestRunWithEvalUsesTheSessionContextWindow` (session window 1000000 and
    model `glm-5.2[1m]`; the old code rendered `/128000`),
    `TestRunWithEvalKeepsAnEvaluatorContextWindow` (explicit 64000 survives) and
    `TestEvaluateLogsContextUsageNumbers` (the log line carries the token count,
    1000000 and the computed percentage).
    Rollback: remove the `UseContextWindow` call from `RunWithEval` and the
    occupancy log line in `Evaluate`. No request, retry or stored-data change.

31. **`fix(compact): keep the session brief and its constraints through compaction`**
    (2026-12-12, Saker eval diagnostics)
    `agent/compact.go`, `agent/evaluator/loop.go`, `exts/prompt/defaults.go`,
    `agent/compact_test.go`, `agent/session/runtime_test.go`,
    `exts/prompt/extension_test.go`, `agent/evaluator/compact_instructions_test.go`
    (new).
    Root cause: `compactHistory` summarized every message before the cut,
    including the first user message. In a Saker executor session that message
    is the brief: the built-in constraints, the fact-writing rules and the
    acceptance criteria in the operator's own words. The summary prompt had no
    constraints column, so compaction replaced the brief with a lossy
    paraphrase and the resumed executor worked from a summary of its own rules;
    the evaluation loop additionally compacted with no `CustomInstructions` at
    all. The first message is now kept verbatim (same message, before the
    summary) and only the messages after it and before the cut are summarized;
    a cut that leaves only the first message reports the existing "nothing to
    compact". `compactRequestPrompt` gained `## Constraints` between `## Goal`
    and `## Progress` (user-stated rules and acceptance criteria quoted
    verbatim, `none stated` otherwise), and the evaluation loop's compaction
    passes a non-empty `CustomInstructions` asking for those constraints
    verbatim. `CompactResult.KeptMessages` counts the preserved first message.
    All callers (`Agent.Compact`, `runAutoCompaction`, the evaluation loop) go
    through the one `compactHistory` path.
    Tests: `go test ./agent ./agent/session ./exts/prompt ./agent/evaluator
    -count=1`. `TestCompactHistoryKeepsTheFirstMessageVerbatim` (byte-identical
    `messages[0]`, summary second, tail unchanged; old code produced 3 messages
    with the brief summarized),
    `TestCompactHistoryReportsNothingWhenOnlyTheFirstMessagePrecedesTheCut`
    (old code made a summary request and succeeded) and
    `TestCompactRequestPromptCarriesTheConstraintsSection` pin the agent and
    prompt halves. Existing threshold/overflow and `/compact` rotation tests
    were refitted to the retained-first-message shape.
    Rollback: restore the previous `compactHistory` slicing, drop the
    `## Constraints` column and the evaluation loop's `CustomInstructions`.
    No stored data is migrated; existing session files compact again on their
    next compaction.

32. **`fix(evaluator): keep the context when compaction has nothing to do`**
    (2026-12-12, Saker eval diagnostics)
    `agent/compact.go`, `agent/evaluator/loop.go`,
    `agent/evaluator/compaction_skip_test.go` (new).
    Root cause: the evaluation loop treated every `a.Compact` error as a
    summarizer failure and called `a.Reset()`. After patch 31, `compactHistory`
    returns "nothing to compact" when the cut leaves only the preserved first
    message — exactly the case whenever the history after the brief is under
    `KeepRecentTokens` (20000) — and "compaction did not reduce context" when
    the summary is not smaller. Both mean nothing happened, not that the
    summarizer failed, but they reached the reset path: the first
    `inherit_context=false` verdict then deleted the whole conversation,
    including the task brief and its constraints. Patch 31 had summarized that
    brief rather than deleting it, so keeping it turned the old lossy outcome
    into a worse one. `compactHistory` now wraps those two outcomes in the
    exported sentinel `agent.ErrCompactionSkipped` (the error text keeps the old
    "nothing to compact" / "did not reduce" phrases). The loop checks
    `errors.Is`: a skipped compaction logs one line with the reason and the
    run's estimated context tokens (numbers only) and continues with the
    unchanged context and the normal feedback injection; a real failure
    (summarizer error, truncated summary, nil provider or resolver) still logs
    `compact failed` and resets as before. `findCompactionCut`, the
    `inherit_context` thresholds and the summary prompt are unchanged.
    Tests: `go test ./agent/evaluator ./agent -count=1`.
    `TestEvalLoopKeepsContextWhenCompactionHasNothingToDo` (first message larger
    than `KeepRecentTokens`, history after it under it: two judgement rounds,
    the brief and history still in the agent and the feedback in the next
    request; on patch 31 the agent was left with 2 messages) and
    `TestEvalLoopKeepsContextWhenCompactionDoesNotReduce` (a summary over a tiny
    history that is not smaller: same retention) pin the skip path. The agent
    package's truncated-summary, threshold and overflow tests still pass,
    pinning the unchanged failure path.
    Rollback: drop the `ErrCompactionSkipped` wrapping and restore the
    unconditional `a.Reset()` in the evaluation loop. No stored data or
    protocol change.

33. **`fix(web): close an archived child session through its node`**
    (2026-12-12, Saker park continuity; incident `r_ubdgfto`)
    `pkg/web/api/session.go`, `pkg/web/service/store_sqlite.go`,
    `pkg/web/api/session_test.go`, `pkg/web/service/child_session_test.go`.
    Root cause: a background subagent session is created by the native tool
    inside the agent process, so the hub archives its events on the parent's
    timeline but has no `chat_sessions` row for it. `Sessions.CloseSession`
    looked the id up in the store first and answered `NOT_FOUND` without
    dispatching, so a control plane that parks a run and closes the delegated
    sessions it observed as ids could not stop them: the node was never told,
    and the children kept emitting events after the parent settled (Saker
    `r_ubdgfto`: child events continued 541s after the settlement; the caller
    gives up silently after its close budget).
    Shape: the optional `api.ChildSessionRouter` store capability resolves a
    child session to the node from its archived route
    (`ChildSessionNode` resolves distinct parent node IDs across archived events).
    Multiple nodes for one child ID cause an error before dispatch. On a store
    `sql.ErrNoRows`, `CloseSession` uses it and dispatches the ordinary
    `CloseAgentSession` to that node; a routed id returns `Accepted` with the
    child id, `closed` state and node id (no row is invented, so child sessions
    never appear in the session list). An id the store cannot route keeps the
    old `NOT_FOUND` answer and never reaches a node. Stores that do not
    implement the capability behave exactly as before.
    Closing the parent session already cancelled and drained its attached
    children: `agent/session/close_cancel_test.go` pins that a parent close
    cancels an in-flight attached child run and releases both identities, and
    the close cascade reaches runs through `sessionState.admit`'s
    `context.AfterFunc`, so no session-layer change was needed.
    Tests: `go test ./pkg/web/api ./pkg/web/service ./agent/session -count=1`.
    `TestCloseSessionDispatchesArchivedChildSessionToItsNode` fails on the
    previous code with `NOT_FOUND` and zero dispatches;
    `TestChildSessionNodeResolvesTheParentNode` pins route resolution and the
    root/unknown negatives. `TestChildSessionNodeRejectsAmbiguousOwnership`
    covers duplicate child IDs across nodes.
    Rollback: drop the optional interface branch and the store method; a store
    `NOT_FOUND` again rejects child ids. No stored schema or protocol change.

34. **`fix(evaluator): stop paying for identical truncated-verdict retries`**
    (2026-12-12, Saker evaluation cost; `r_ttggmph`, `r_6lz733o`, `r_jqka3xe`,
    `r_mefpbis`)
    `agent/evaluator/evaluator.go`, `agent/provider/types.go`, `agent/loop.go`,
    `agent/evaluator/verdict_diag_test.go`.
    Root cause: the verdict is one tool call with a 2048-token `MaxTokens`.
    Reasoning-heavy models were cut mid-arguments
    (`finish_reason=length` → `unmarshal verdict: unexpected end of JSON`),
    and `Evaluate` retried the identical request `MaxRetries` times with a 1s/2s
    backoff. Truncation is not transient: the same budget reproduces it, and
    every attempt bills the whole evaluator context again. Four Saker runs
    spent 1.46M-6.15M tokens each before settling as `eval_failed`.
    Shape: `provider.OutputLimitFinishReason` is the shared spelling table
    (`length`/`max_tokens`/`max_output_tokens`; the agent loop's private helper
    now delegates to it). `call` marks a cut-off answer with
    `errVerdictTruncated` after the existing shape warning. `Evaluate` handles
    that sentinel apart from transient failures: it retries exactly once with
    `verdictTruncatedMaxTokens` (8192) and a compact-answer instruction
    appended to the user prompt (one short sentence for `reason` and
    `feedback`). Any failure on that larger request ends evaluation.
    Before escalation, ordinary failures retain their existing retry budget.
    The decoder requires all five non-null schema fields, including explicit
    false values. Incomplete objects cannot silently produce a verdict.
    Tests: `go test ./agent/evaluator -count=1`.
    `TestTruncatedVerdictWarningNamesTheResponseShape` now pins 2 calls, the
    2048→8192 escalation, the compact instruction and the unchanged shape
    warning; `TestTruncatedVerdictSucceedsAfterTheEscalatedRetry` pins the
    recovered path and that both attempts' tokens are counted.
    `TestVerdictRequiredFields` covers missing and null fields.
    `TestVerdictMixedFailureStopsAfterEscalation` checks the final request
    count and cumulative usage when the second error changes type.
    Rollback: remove the sentinel branch, the two constants and the provider
    helper delegate; retries return to the identical-request loop.

## Superseded patches

These commits were on `saker/fixes` and are intentionally **not** carried after
the 2026-11-09 rebase. Do not reintroduce them without new evidence.

- **`fix(bash): give foreground shells EOF on stdin`**,
  **`fix(bash): keep stdin only for wait>0 background sessions`**,
  **`fix(bash): preserve stdin ownership and interactive script input`**,
  and the matching `docs: note wait>0 stdin behavior` commit.
  Upstream `a06d054a` (#197) now fixes the same hang: `keepStdin` is set only
  for `wait > 0`, the interpreter closes the otherwise-unused pipe writer for
  foreground non-interactive commands, an explicit `BashExecOptions.Stdin`
  still wins, and `docs/user/tools.md` documents the EOF / `wait>0` /
  `tmux send-keys` contract. The upstream tests are
  `tools/terminal/interpreter_test.go`; verify with
  `go test ./tools/terminal`. The regression history is recorded in the fork commits.

- **`fix(config): accept Saker-owned provider metadata`** (removed 2026-12-12).
  The patch tolerated `llm.providers[].paused`, `tier`, `fallback`,
  `max_concurrency` and `api_keys` in `pkg/config`. Those are Saker's admission
  and scheduling metadata: Saker's own settings writer deletes `llm.providers`
  and those keys before it hands the harness a runtime document
  (`internal/settings/runtime.go` in the Saker checkout), so no harness process
  the product starts ever sees them. The only consumer was a standalone
  `aiscan` reading the operator's `~/.cyber/cyber.yaml` directly, and that is a
  caller-side configuration projection, not a harness field. Removing the
  fields restores the strict parser; `pkg/config` no longer inherits the
  operator's real file (`TestFullPriorityChain` now uses `isolatedContext`, see
  patch 14). If a supported caller needs to read an operator file directly, it
  must write a harness-only projection first, the way Saker already does for
  every Hub and scan process. Verify with `go test ./pkg/config ./cmd/cyber-scan`.

- **`feat(harness): let embedded hosts exclude native tools`** (removed
  2026-12-12). `pkg/harness.Config.ExcludeTools` was a library-only switch for
  keeping the native `subagent` tool out of a session. The product does not
  embed `pkg/harness` (Saker runs the built Hub and scan binaries and sets
  `CYBER_AGENT_ROLE=embedded` plus `CYBER_EXCLUDE_TOOLS` for actual tool names
  in their environment, see Saker `hostEnv`), so the library field had no
  consumer and duplicated the distribution switches that `cmd/cyber-scan`
  already parses. Verify with `go test ./pkg/harness ./cmd/cyber-scan`.

Not adopted from upstream: the flat guardrail `Rules` embed added by #205. Upstream
renamed `JEVConfig` to `Rules`, embedded it in `Config`, and moved
`level`/`on_error`/`criteria` to the `guardrail` top level. Saker's operator file
nests those rules under `guardrail.jev`, and the fork's pluggable-judge patch
(Local patches 18) owns that configuration shape, so the merge kept the fork's
`Config{JEV JEVConfig}` and `newJEVPolicy`; the guardrail docs, tests and
`TestNestedJEVRules` were adapted back to the nested shape. Everything else from
#205 is adopted, including flat root sections for every other extension.

## Tests

Use the regression tests listed with each patch. For provider routing and
configuration checks, the focused suites are:

```sh
go test ./agent/provider ./pkg/config
```

## Build and deploy

Use the [Saker quick start](https://github.com/kksty/saker#快速开始) and its
`scripts/build-harness.*` with the same fork checkout for the Hub and scan
binaries. The scripts select platform tags and build `cmd/cyber-harness` and
`cmd/cyber-scan`. Pass the directory of a review worktree explicitly when
checking an upstream merge.

Record the fork commit, working tree state and AOP check with the build.
Check both executables with `go version -m`. Disk metadata identifies the
artifacts, while running processes may still use a previous build.

## Rule

Confirm whether a bug belongs to the caller, the protocol contract or the fork.
For each patch, record the cause, regression test and rollback notes in its commit.
