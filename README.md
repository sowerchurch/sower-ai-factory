# Sower AI Factory

A supervised AI delivery runner written in Go. It launches **OpenCode** to find
approved Jira Tasks, read their Confluence RFCs through your existing Atlassian
MCP connection, and produce validated delivery artifacts. Jira REST credentials,
API tokens, and separate bot accounts are not required.

Linux and macOS are supported on x86-64 and ARM64. Windows is not supported.
Installation never starts execution: every run is explicit unless you configure
your own scheduler.

## How it works

```mermaid
flowchart LR
    Human["Human approves a Jira Task"]
    Scheduler["Operator or scheduler"]
    Factory["sower-factory<br/>local supervision and recovery"]
    State[("SQLite run state")]
    OpenCode["OpenCode<br/>reasoning and implementation"]
    MCP["Authenticated Atlassian MCP"]
    Jira["Jira"]
    Confluence["Confluence"]
    Git["Worktree / GitHub"]

    Human --> Jira
    Scheduler -->|run-once| Factory
    Factory <--> State
    Factory -->|bounded process| OpenCode
    OpenCode <--> MCP
    MCP <--> Jira
    MCP <--> Confluence
    OpenCode <--> Git
```

The boundary is deliberate: the CLI owns local locking, process limits,
checkpoints, cancellation, and recovery. OpenCode alone interprets delivery
policy and accesses Jira or Confluence through Atlassian MCP. The CLI is not a
Jira REST client and does not hold a second Atlassian login.

## Install on Linux or macOS

Prebuilt binaries require no Go toolchain or root access. The installer needs
`curl`, `tar`, and `sha256sum` on Linux or `shasum` on macOS.

Install the latest release with one command as your normal user (no `sudo`):

```sh
curl -fsSL --proto '=https' --proto-redir '=https' \
  https://github.com/sowerchurch/sower-ai-factory/releases/latest/download/setup.sh | sh
```

This executes the downloaded script. For inspection first and explicit download
failure handling, use the download-then-run alternative below. A plain POSIX
pipeline reports the last command's status, so do not treat its exit code alone
as proof of a successful download; verify the installed version afterward.

```sh
curl --fail --show-error --location --proto '=https' --proto-redir '=https' \
  https://github.com/sowerchurch/sower-ai-factory/releases/latest/download/setup.sh \
  --output setup.sh &&
  sh setup.sh
```

To inspect the installer first, run only the `curl` command, review
`setup.sh`, then run `sh setup.sh`. By default it verifies the release checksum
and archive contents before atomically installing only `sower-factory` into
`$HOME/.local/bin`. It does not invoke `sudo`, edit shell configuration, create a
profile, install Companion, or launch OpenCode.

If the default directory is not already on your `PATH`:

```sh
export PATH="$HOME/.local/bin:$PATH"
sower-factory --version
```

The export affects the current terminal. Add it to your shell's startup file
(for example `~/.bashrc` or `~/.zshrc`) if you want it in new terminals. For a
custom destination, use the export command printed by the installer.

Re-run the download-and-install command to upgrade. To use a custom binary
directory or install a retained build from [Releases](https://github.com/sowerchurch/sower-ai-factory/releases):

```sh
INSTALL_DIR="$HOME/bin" sh setup.sh
sh setup.sh --version 'build-<full-commit-SHA>'
```

Replace the placeholder with an actual full commit SHA. To uninstall the
default binary:

```sh
rm -- "$HOME/.local/bin/sower-factory"
```

Every successful push to `main` publishes a `build-<full40hexsha>` release and
marks it latest after native tests and bundle verification pass. A merge alone
does not mean the release is available; check [Actions](https://github.com/sowerchurch/sower-ai-factory/actions)
and [Releases](https://github.com/sowerchurch/sower-ai-factory/releases).

Each release includes `setup.sh`, `SHA256SUMS`, and these binary-only bundles:

| Platform | Archive |
| --- | --- |
| Linux x86-64 | `sower-factory_linux_amd64.tar.gz` |
| Linux ARM64 | `sower-factory_linux_arm64.tar.gz` |
| macOS Intel | `sower-factory_darwin_amd64.tar.gz` |
| macOS Apple Silicon | `sower-factory_darwin_arm64.tar.gz` |

The installer selects the matching bundle automatically; clients do not need
to clone this repository or run `make install`. That Make target is for source
development, not downloading a release.

## Set up a profile

Runtime/setup prerequisites: Git, OpenCode with model access, Companion, and access to the private `sowerchurch/sower-ai-guardrails` repository. Your normal OpenCode configuration must have authenticated Atlassian MCP access. Setup uses an available Companion executable; it does not bootstrap Companion through Go.

```sh
# Prepare files only; execution remains disabled for a new profile.
sower-factory install --project-dir "$HOME/projetos/sower-monorepo"
sower-factory check
```

Default profile directories:

- Linux: `${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory`
- macOS: `$HOME/Library/Application Support/sower-ai-factory`

Use `--profile /absolute/path` consistently on profile commands to override the default. Runtime commands also accept `--config /path/to/factory/runtime.json`; when both flags are supplied, the config must be inside the profile. Keep profiles private and avoid symlinked paths.

Ask an agent using Atlassian MCP to resolve and verify the intended human approver's Jira account ID; do not guess it. After reviewing permissions and explicitly consenting to headless automatic tool execution:

```sh
sower-factory install --account-id VERIFIED_ACCOUNT_ID \
  --project-dir "$HOME/projetos/sower-monorepo" --enable
sower-factory check
sower-factory doctor
```

Replace `VERIFIED_ACCOUNT_ID` before running. `--enable` sets `enabled` and `auto_approve`; it does **not** approve Tasks or start execution. An existing nonempty approval list is preserved. Installation without `--enable` does not disable an already-enabled profile.

For setup and execution in one command, use `start` instead:

```sh
sower-factory start --project-dir "$HOME/projetos/sower-monorepo" \
  --account-id VERIFIED_ACCOUNT_ID --enable
```

`start` prepares and checks the profile, checks local readiness, then runs one
foreground invocation. It does not install external prerequisites, approve
Tasks, start a daemon, or configure recurring polling. On an already-configured
profile, use just `sower-factory start`. Tool-execution consent must already be
configured or explicitly supplied with `--enable`.

Upgrades preserve operator configuration, credentials, existing run data/worktrees, personal OpenCode settings and Companion stores. Unchanged managed files are upgraded using a hash manifest; locally edited managed files produce a named conflict instead of being overwritten.

## Configuration and authentication

Edit `<profile>/factory/runtime.json`:

- `project_dir`: the application checkout.
- `authorized_account_ids`: verified human Jira accounts allowed to approve work.
- `jira_project` / `task_type_id`: defaults are `SOW` / `10003` (Tarefa); verify actual workflow statuses through MCP.
- `enabled` and `auto_approve`: both must be true for execution. Automatic tools are a separate consent from Task approval; review effective OpenCode permissions first.
- `max_runtime_seconds`: invocation timeout, from 1 to 86400 seconds.
- `allow_push`: defaults to false; instructs the agent to stop at validated local artifacts rather than publish a PR.

An operator may add `quality_gate_waivers` to an exact-issue entry in
`operator_authorizations`. Each list entry has required fields `human_account_id`
(matching the grant's authorized account and `authorized_account_ids`), `check`
(`build`, `tests`, `formatting`, `static-analysis`, `coverage`,
`dependency-vulnerabilities`, or `duplication`), `action` (`continue`, `deliver`,
or `create-pr`), `rationale`, trusted `source`, `policy_revision`, and
`candidate_sha` (40-character lowercase commit SHA). `policy_revision` is also a
40-character lowercase hexadecimal SHA. A grant can list multiple distinct checks.
`expires_at` must be RFC3339; `revoked` is boolean. Expired or revoked records
remain audit data but must not be treated as applicable authorization.

The following fragment is merged into an otherwise valid existing operator grant;
it is not a standalone runtime configuration (the grant still requires existing
RFC, scope, baseline, permissions, workflow-guidance and path fields):

```json
{
  "issue": "SOW-123",
  "authorized_account_id": "verified-account-id",
  "quality_gate_waivers": [{
    "human_account_id": "verified-account-id",
    "check": "dependency-vulnerabilities",
    "action": "create-pr",
    "rationale": "Delivery accepted with the documented dependency findings.",
    "source": "operator grant / attributable human instruction reference",
    "policy_revision": "0123456789abcdef0123456789abcdef01234567",
    "candidate_sha": "89abcdef0123456789abcdef0123456789abcdef",
    "expires_at": "2030-01-01T00:00:00Z",
    "revoked": false
  }]
}
```

Record and verify the adopted canonical policy revision before using waivers; a
proposed/unmerged revision does not activate them. The configuration grant is
trusted provenance and must not require a second Jira-authored waiver approval;
authorized human Jira replies may also convey a waiver under canonical policy.
Arbitrary Jira comments are not provenance. A waiver preserves the underlying
failed/unknown verdict and never calls it passed. It applies only to its named QA
gate, not security/access controls, external branch/platform protections, or
independent actual-final-commit review. It does not authorize readiness-label
changes; keep human handoff unless readiness transition is separately authorized.
Runtime guidance is agent-enforced, not a technical policy enforcement boundary.

Execution uses your **normal OpenCode user and project configuration**, including Atlassian OAuth and project agent routing. It does not redirect `XDG_CONFIG_HOME` to the factory profile. In your usual OpenCode session, confirm Atlassian MCP and model authentication work for the same OS user. Never print or commit credentials or OAuth state.

`check` validates installed managed files offline. `doctor` checks local runtime readiness; neither proves live model/MCP authentication or successful delivery.

## Run and observe

```sh
# Explicitly invoke one polling/dispatch attempt in the foreground.
sower-factory run-once

# Inspect without starting another dispatcher.
sower-factory status --json
sower-factory watch
sower-factory logs --follow
sower-factory logs --stderr
```

`run-once` stays in the foreground until the invocation finishes. Startup,
activity summaries and a periodic heartbeat go to stderr, so a quiet worker
does not look like a frozen terminal. A heartbeat proves supervision is still
running, not that Jira work has progressed. The final structured result stays
on stdout; inspect full events with `logs` in another terminal.

`watch` observes state; it is not a polling scheduler. `logs` shows structured events, while `--stderr` selects diagnostics. Polling consumes model tokens even if no Task is ready.

### Background execution on Linux

After installing and configuring your profile, manage recurring execution with:

```sh
sower-factory background enable
sower-factory background status
sower-factory background disable
# Custom profile: append --profile /path/to/profile
```

`enable` activates the existing systemd user timer. It schedules `run-once` one minute after each invocation finishes; runs do not overlap. It does not approve Tasks or grant automatic-tool consent. Only one profile can own the background units per user. `disable` stops future scheduled invocations without terminating a run already in progress.

After updating the CLI, run `sower-factory install` to refresh the profile, then `sower-factory background enable` to apply the one-minute schedule to an existing timer. Use the same `--profile DIR` for both commands if you use a custom profile. The original unmodified 15-minute timer can be upgraded only when its service still matches the selected profile; modified or foreign units are not overwritten.

`background enable` resolves `opencode_bin` using your current PATH and saves its absolute path in the runtime configuration. This keeps systemd from selecting a different OpenCode installation. An explicitly configured absolute path remains unchanged. To select another installation later, update `opencode_bin` and run `background enable` again.

The systemd user manager still needs the required tool PATH and authenticated environment; local readiness checks do not prove model or MCP authentication. To diagnose service startup errors, use `journalctl --user -u sower-ai-factory.service`. These commands do not configure execution after logout or copy credentials.

Installation still never activates a scheduler. On other platforms, choose your own scheduler and invoke `run-once` with the same profile and authenticated environment. Missed invocations are not automatically replayed by the CLI.

## Commands

```sh
sower-factory install [--project-dir DIR] [--account-id ID] [--enable]
sower-factory start [--project-dir DIR] [--account-id ID] [--enable]
sower-factory check                     # Validate managed profile files offline
sower-factory doctor [--json]           # Check local runtime readiness
sower-factory run-once                  # Run one bounded polling/dispatch attempt
sower-factory background enable         # Enable recurring execution (Linux systemd)
sower-factory background disable        # Stop scheduling; leave active work alone
sower-factory background status         # Inspect the systemd timer and service
sower-factory status [--json]           # Inspect the latest durable state
sower-factory watch                     # Observe state changes; does not dispatch
sower-factory logs [--follow] [--stderr]
sower-factory cancel ISSUE              # Request cancellation by Task or run:ID
sower-factory recover ISSUE --reason TEXT
sower-factory --help
sower-factory --version
```

Profile commands accept `--profile DIR`. Runtime commands also accept
`--config FILE`; if both are supplied, the config must be inside the profile.
Like `install` and `check`, `start` and `background` use `--profile` rather than `--config`.
`doctor` is intentionally offline and treats unknown readiness checks as
unhealthy. `recover` records that a human investigated an uncertain run; it is
not a shortcut for marking work successful.

## Interruption, cancellation and recovery

The runner persists intent before starting OpenCode. Failures, missing/malformed results and interrupted execution can require investigation; a zero process exit is not proof of task completion. An uncertain invocation is not silently relaunched.

After Ctrl-C, you can run `run-once` again without manual recovery when the runner verifies that its worker group stopped. The next invocation receives the interrupted context and must reconcile prior work and remote effects before selecting work. Uncertain cleanup, crashes, and existing `recovery_required` checkpoints still require investigation and `recover`; cancellation does not undo external actions.

Failures durably confirmed to have occurred before a worker started are
automatically unblocked on the next attempt, without deleting their history or
task context. An incomplete launch record is not proof that no worker started.
Connection resets such as `ECONNRESET` remain ambiguous and are not cleared
automatically, even when the recorded process is gone.

When investigation is required, the error identifies the interrupted run and
prints commands for its profile to inspect status/logs and record recovery.
Follow those commands only after checking the worker and any external actions;
recovery does not undo Jira updates, pushes or PR creation.

```sh
sower-factory status --json
sower-factory cancel SOW-123

# Only after investigating and resolving uncertainty:
sower-factory recover SOW-123 --reason "Investigated and resolved the interrupted attempt"
```

Both `cancel` and `recover` also accept `run:ID` from the recorded run identity. Inspect logs, saved state, Jira, the worktree and actual processes before recovery. Recovery must not bypass a surviving worker or replay uncertain external actions; it preserves prior context rather than declaring delivery successful.

Use one factory per Jira queue. Local locks cannot coordinate different PCs. Process groups do not contain detached processes or remote operations, so cancellation does not prove those stopped. State is not a backup.

## Task policy

The supplied polling instructions require:

- **Epic + Tasks only; never Subtasks or Epic execution.** Only approved Tasks with `ai-ready`, the ready status and no unresolved decision label are candidates.
- Verify attributable human approval, current linked/approved Confluence RFC, acceptance criteria, scope and dependencies through MCP. Labels alone are not authorization; missing or ambiguous approval blocks execution.
- Reconcile saved task, worktree, branch, comments and PR before new work; keep one delivery per Task. Persist intended external actions before publication and reconcile uncertain outcomes rather than duplicating comments/PRs.
- Follow repository `AGENTS.md`, `CLAUDE.md`, required roles and skills. Missing mandatory roles block application changes, not MCP connectivity checks. Do not invent placeholder roles.
- Delegate implementation using existing project roles; require independent validation against the final commit before a draft PR. No automatic merge, deployment or production migration.
- Batch blocking questions in a numbered Jira comment, checkpoint, and stop. Require complete human answers and a renewed ready handoff; never self-approve or silently choose defaults.

The Go runner enforces local exclusion, process bounds and durable recovery. **The agent performs Jira eligibility checks and publication reconciliation through MCP.** This is not a deterministic Jira policy engine or OS sandbox; the normal OpenCode profile may expose other MCPs and host credentials.

## AI-assisted setup prompt

```text
Configure Sower AI Factory for this Linux/macOS user using the Go CLI and my
normal OpenCode orchestrator, project routing and authenticated Atlassian MCP.
Read README.md, the installed runtime config, status and logs. Preserve personal
settings, credentials, Companion stores, application changes and run artifacts.

Resolve and verify my intended human approver through MCP; ask if unclear.
Inspect actual Jira Task types/statuses and RFC 0018 (page 52559875). Preserve
existing approval lists unless I authorize a change. Do not invent roles or
change application repository instructions without permission.

Use sower-factory install/check/doctor for setup and report their offline limits.
Verify live model/MCP access with read-only requests. Ask before --enable or
start/run-once unless I explicitly authorized them. Setup is not Task approval.
Do not start a scheduler automatically, clear recovery state or duplicate a
dispatcher. Investigate uncertain actions before requesting recovery approval.

Only human-approved eligible Tasks may execute. Never self-approve, merge,
deploy, run production migrations or broaden scope. Report configured values
(no secrets), checks performed, runtime state and remaining human decisions.
```

## Development and verification

Building from source requires Go 1.25+; Make is optional:

```sh
git clone https://github.com/sowerchurch/sower-ai-factory.git
cd sower-ai-factory
make build
./bin/sower-factory --help
go test ./...
go vet ./...
sh scripts/test-install.sh
```

`make install` builds and prepares a profile; `make check` builds and checks it. Neither starts execution. Make's `INSTALL_DIR` means the **profile destination**, unlike `setup.sh`'s binary destination. Optional Make arguments are `APPROVAL_ACCOUNT_ID`, `PROJECT_DIR`, and `ENABLE=1`. `make bundle` builds all four release archives and checksums under `dist/`.

Tests use local fixtures and fake OpenCode executables; they do not call models or mutate Jira. CI runs native Linux, macOS ARM64 and macOS Intel tests, installer adversarial tests and bundle verification. Prove an intentionally approved real delivery and an interruption drill before relying on unattended operation. No token/cost accounting or external outage detector is included.

Setup keeps Companion home/configuration under `<profile>/companion`, separate from personal Companion state, with its own clone of `sowerchurch/sower-ai-guardrails`. The pinned [`guardrails/`](guardrails/) submodule is a reference, not Companion's writable store.

- [RFC 0018](https://sowerchurch.atlassian.net/wiki/spaces/Sower/pages/52559875)
- [Organization guardrails](https://github.com/sowerchurch/sower-ai-guardrails)
