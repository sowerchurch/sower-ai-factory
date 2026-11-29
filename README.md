# Sower AI Factory

A standalone Go CLI that asks **OpenCode to poll Jira through your existing Atlassian MCP**. No Python, Jira REST client, API token or separate bot account is required. Linux and macOS are supported on AMD64 and ARM64; Windows is not supported.

Installation does **not** start execution. There is no mandatory daemon, systemd service or OS scheduler. Local locks prevent overlapping invocations, and durable state blocks automatic replay after uncertain execution.

## Install or upgrade the CLI

Download the installer, inspect it, then run it as your normal user—not with `sudo`:

```sh
curl --fail --location --proto '=https' --proto-redir '=https' \
  https://github.com/sowerchurch/sower-ai-factory/releases/latest/download/setup.sh \
  -o setup.sh
less setup.sh
sh setup.sh
export PATH="$HOME/.local/bin:$PATH"
sower-factory --version
```

The installer requires `curl`, `tar`, and `sha256sum` (Linux) or `shasum` (macOS). It selects the native archive, verifies its SHA-256 checksum and contents, then atomically installs only `sower-factory` into `~/.local/bin`. It does not configure a profile, install Companion or invoke OpenCode. No Go compiler or Python is needed to install the release binary.

Re-run the installer to upgrade to the latest published build. To pin a release, use `sh setup.sh --version build-<full40hexsha>`, replacing the placeholder with the full commit SHA. `INSTALL_DIR=/absolute/bin/path sh setup.sh` changes the **binary destination**.

Every successful push to `main` publishes a `build-<full40hexsha>` release and marks it latest after native tests and bundle verification pass. Each release contains four platform archives, `setup.sh`, and `SHA256SUMS`. A merge alone does not mean the release is already available; check [Actions](https://github.com/sowerchurch/sower-ai-factory/actions) and [Releases](https://github.com/sowerchurch/sower-ai-factory/releases).

## Configure a profile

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

Upgrades preserve operator configuration, credentials, existing run data/worktrees, personal OpenCode settings and Companion stores. Unchanged managed files are upgraded using a hash manifest; locally edited managed files produce a named conflict instead of being overwritten.

## Configuration and authentication

Edit `<profile>/factory/runtime.json`:

- `project_dir`: the application checkout.
- `authorized_account_ids`: verified human Jira accounts allowed to approve work.
- `jira_project` / `task_type_id`: defaults are `SOW` / `10003` (Tarefa); verify actual workflow statuses through MCP.
- `enabled` and `auto_approve`: both must be true for execution. Automatic tools are a separate consent from Task approval; review effective OpenCode permissions first.
- `max_runtime_seconds`: invocation timeout, from 1 to 86400 seconds.
- `allow_push`: defaults to false; instructs the agent to stop at validated local artifacts rather than publish a PR.

Execution uses your **normal OpenCode user and project configuration**, including Atlassian OAuth and project agent routing. It does not redirect `XDG_CONFIG_HOME` to the factory profile or use legacy `factory/credentials.env`. In your usual OpenCode session, confirm Atlassian MCP and model authentication work for the same OS user. Never print or commit credentials or OAuth state.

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

`watch` observes state; it is not a polling scheduler. `logs` shows structured events, while `--stderr` selects diagnostics. Polling consumes model tokens even if no Task is ready.

For recurring execution, choose your own scheduler and invoke `run-once` with the same profile and authenticated user environment. Linux setup includes optional systemd artifacts inside the profile, but never activates them. No scheduler is required on either platform; missed invocations are not automatically replayed by the CLI.

## Migrate from the Python/systemd installation

Do not run the old dispatcher alongside the Go CLI. On Linux, `install` and `run-once` refuse detected legacy units in your conventional user unit directory and report manual migration steps. The CLI does not stop or remove them for you.

1. Inspect and disable the old timer: `systemctl --user disable --now sower-ai-factory.timer`.
2. Stop the old service: `systemctl --user stop sower-ai-factory.service`.
3. Archive the known old service/timer files from `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user`, then run `systemctl --user daemon-reload`. Move only files that actually exist; preserve custom units for investigation.
4. Confirm no old worker remains, install the Go profile, and run `check`, `doctor` and `status` before explicit execution.

Detection covers only that conventional directory, not every possible scheduler. Preserve historical databases, checkpoints and artifacts; do not clear state to bypass recovery. Python launch/service scripts and the old configure/check/start behavior of `make install` no longer apply.

## Interruption, cancellation and recovery

The runner persists intent before starting OpenCode. Failures, missing/malformed results and interrupted execution can require investigation; a zero process exit is not proof of task completion. An uncertain invocation is not silently relaunched.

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
run-once unless I explicitly authorized them. Setup is not Task approval.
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
