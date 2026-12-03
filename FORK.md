# Saker fork of cyber-harness

Saker uses the Hub and scan node from the `saker/fixes` branch of
[kksty/cyber-harness](https://github.com/kksty/cyber-harness). Upstream lives at
[chainreactors/cyber-harness](https://github.com/chainreactors/cyber-harness).

## Remotes and branches

| Remote | Branch | Role |
|---|---|---|
| `upstream` | `master` | Upstream source |
| `origin` | `master` | Merge base of the fork, published |
| `origin` | `saker/fixes` | Maintained Saker fork |

`master` is not a mirror of upstream: it carries the fork's patches (see
[Local patches](#local-patches)), merged through `chore/harness-sync`, and
`saker/fixes` adds the fork-only commits on top of it. `master` may lag
`upstream/master` by the commits not merged yet, so compare both sides before
assuming either one is current. The maintained fork uses merge commits and
fast-forward updates.

## Sync upstream

Fetch the two remotes separately. Compare the published fork with upstream
before creating a review worktree. `git cherry` can identify identical
patches. For refactored code, compare the affected behavior and its tests.

```sh
git fetch origin
git fetch upstream
git rev-list --left-right --count upstream/master...origin/saker/fixes
git cherry upstream/master origin/saker/fixes
git worktree add -b chore/harness-sync ../harness-sync origin/saker/fixes
git -C ../harness-sync merge upstream/master
```

For each merge conflict, check the upstream behavior and the contract the fork
test protects. If upstream supersedes a patch, keep the upstream implementation
and record the replacement in [Superseded patches](#superseded-patches).
During review, compare the worktree with both parents and run the tests for
the touched contracts.

From the Saker checkout, compare its generated AOP files with the candidate
fork using `go run ./cmd/saker-gate -check-aop-protos -harness-dir ../harness-sync`.
Run the affected package tests before updating `saker/fixes`. Publish approved
changes as a fast-forward of the remote fork branch.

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

## Local patches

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
   existed while gogo wrote relative to the host root. Base.ResolvePaths now
   uses execution directory, then invocation context, then startup default;
   gogo, spray, zombie, neutron, proton, scan and katana use that boundary.
   Existing path normalizers in gogo/katana are removed in favor of the common
   resolver. No process-wide chdir or mutation of the shared command is used.
   Explicit native file arguments follow the command's shell directory,
   including after cd. This does not rewrite scanner-internal default config
   or scratch paths, and does not create missing output parent directories.
   A foreground proton with empty stdin reports missing input rather than
   a successful no-findings scan; explicit empty files remain valid input.
   Tests: actual gogo through shell and registry, loopback-only input/output,
   shell cd, resolution precedence and concurrent calls; existing command and
   terminal regressions. The gogo directory regression fails on the previous
   binding and passes on the new one. Rollback: restore the previous checkout
   and rebuild the executor; no user data migration is performed.

7. **Null device arguments and environment contracts** (2026-11-06, Saker D129)
   Touch passed `/dev/null` to the built-in curl output flag on Windows.
   The embedded shell already maps null redirection correctly; curl instead
   joined that path to the case directory. Its file resolver now maps the
   POSIX null device to os.DevNull for body, header, trace and file inputs.
   Loopback HTTP regressions cover body/header/trace discard with write-out,
   and the terminal regression proves shell redirection needs no new handler.
   Native bash descriptions identify the host OS/architecture and POSIX
   interpreter; file schemas identify session-relative paths. Arsenal knowledge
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

13. **Accept Saker-owned provider metadata** (2026-11-15)
    `pkg/config/options.go`.
    Saker stores `paused`, `tier`, `fallback`, `max_concurrency` and
    `api_keys` beside the harness fields in the operator's
    `~/.cyber/cyber.yaml`. A standalone `aiscan` (or a test that reads the real
    file) failed the strict config validator with
    `unknown configuration field llm.providers[0].paused`. The struct now
    accepts those keys and ignores them; Saker's filtered per-host runtime copy
    still strips them, so provider behavior and secret handling are unchanged.
    Test: `go test ./cmd/aiscan -run TestInboxHostRejectsRemoteTransport`.

14. **Isolate configuration-precedence tests from operator state** (2026-11-16)
    `pkg/config/loader_test.go`.
    Changing only the working directory still overlays the real user
    `~/.cyber/cyber.yaml`. Environment fallback tests therefore inherited an
    active profile, failed on developer machines, and could print operator
    credentials in assertion output. Reuse the existing `isolatedContext`
    fixture for project, home, executable and environment discovery; supply
    only each test's synthetic environment through `Context.LookupEnv`.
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

20. **Give the Windows shell tests the host's coreutils PATH** (2026-11-26,
    Windows test reliability)
    `tools/terminal/testmain_windows_test.go` (new),
    `tools/terminal/bash_syntax_test.go`, `tools/terminal/foreground_windows_test.go`.
    Root cause: the bash tool is an embedded POSIX interpreter, so external
    commands (`cat`, `wc`, `sleep`, …) resolve from PATH. The production host
    already prepends Git for Windows' `usr\bin` before starting an agent shell
    (Saker's `host.childEnv`), but `go test ./tools/terminal` ran the interpreter
    with the bare developer PATH: `cat`/`wc` were "executable file not found in
    %PATH%" and `sleep 30` exited immediately, so the foreground-cancel
    regression reported "canceled command continued". A windows-only `TestMain`
    now performs the same PATH prepend (git-on-PATH sibling first, then Program
    Files, `%LOCALAPPDATA%\Programs\Git`, scoop, MSYS2). `requirePOSIXShell` now
    genuinely checks `cat`/`wc`/`sleep` and skips with an install hint when none
    is found, so a machine without Git/MSYS2 skips instead of failing.
    Tests: `go test ./tools/terminal -count=1` passes on Windows with Git for
    Windows installed; without one the affected tests skip.
    Rollback: delete the windows `TestMain` and restore `requirePOSIXShell` to
    the empty helper; test-only change, no runtime behavior.

21. **`feat(scanner): exclude the benchmark role contract via
    CYBER_EXCLUDE_TOOLS=benchmark`** (2026-12-01, Saker embedded-host role
    contract)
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
    it. `CYBER_EXCLUDE_TOOLS` gains the recognized name `benchmark`: the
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
    `TestExcludedBenchmarkRemovesOKFAndBenchmarkContract` pins the composition
    root with and without the variable (T4).
    Rollback: start the scan node without `benchmark` in
    `CYBER_EXCLUDE_TOOLS`; no configuration field, flag or stored data is
    involved. Reverting the code restores the single-file skill and the
    combined prompt contribution.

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

23. **`feat(harness): let embedded hosts exclude native tools`**
    (2026-12-03, Saker embedded-host delegation)
    `pkg/harness/{harness.go,harness_test.go}`.
    Root cause: `harness.New` appended the native `subagent` tool whenever a
    session runtime was configured. The only switch was `CYBER_EXCLUDE_TOOLS`,
    parsed in `cmd/cyber-scan`, so a library embedder using `pkg/harness` could
    not keep the tool out — for example a host that owns its own delegation
    ledger and accounts for child sessions itself. `Config.ExcludeTools []string`
    now omits model-facing tools by name with the same case-insensitive,
    trimmed vocabulary as the scan-node variable. Only the tool registration is
    skipped; the subagent extension and its definitions stay installed for other
    consumers, and scan-node behavior is unchanged.
    Tests: `go test ./pkg/harness`; the new
    `TestSessionHarnessExcludeToolsOmitsTheSubagentTool` fails on the previous
    constructor for the excluded case.
    Rollback: leave `Config.ExcludeTools` empty. No default behavior, tool
    schema or stored data changes.

24. **`fix(hub): persist the browser IOA store next to the hub database`**
    (2026-12-03, Saker message continuity)
    `cmd/cyber-harness/{main.go,main_test.go}`,
    `cmd/cyber-scan/{ioa.go,ioa_composition.go,ioa_serve_test.go,cli_test.go}`,
    `exts/ioa/server/{options.go,options_test.go}`,
    `tools/ioa/server/service_test.go`.
    Root cause: the hub built `ioaserver.NewBrowser` with `AccessKey` only, so
    `tools/ioa/server` fell back to `:memory:`; every hub restart lost IOA
    spaces, messages and per-recipient cursors, turning a restart into a silent
    message gap the operator could not see. `ioaDatabase` now derives
    `<dir of --db>/ioa.db` for a file-backed hub and keeps `:memory:` only for
    an explicitly in-memory one. The IOA server already supported `Database`;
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
    collaboration text, reviewer replies) pass through unchanged. The refusal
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
    Root cause: the rotated continuation id existed only in the `/resume`
    result text (`已恢复 N 条消息：<path>（session=<id>）`). `CommandResult` had no
    session field and the continuation's own `SessionStarted.ParentSessionId`
    is on a timeline that cannot be read before the id is known, so an AOP
    caller (Saker `internal/aopexec/history_resume.go`) had to parse the
    sentence. The field closes that: `Session.Command` writes the session id
    into every result after the handler returns, and a rotating command has
    already rotated, so the value is the continuation. The sentence keeps the
    id for the console reader but is no longer a contract.
    Tests: `go test ./agent/session -run TestResumeCommandIsWorkspaceScoped`
    (asserts `session_id == rotated`); Saker pins its side with
    `TestContinuationFromResultReadsTheStructuredField` and
    `TestNativeCommandAcceptsResultReply`.
    Rollback: drop the field from the proto and regenerate; revert the
    `Session.Command` wrapper and the test assertions. No stored data change.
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

Record the fork commit and AOP check with the build. Deployment is the built
`saker` binary plus the data directory; `saker --help` lists every start flag.

## Rule

Confirm whether a bug belongs to the caller, the protocol contract or the fork.
For each patch, record the cause, regression test and rollback notes in its commit.
