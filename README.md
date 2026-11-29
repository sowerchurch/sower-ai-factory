# Sower AI Factory

A systemd user timer asks **OpenCode to poll Jira through your existing Atlassian MCP**. No Jira REST client, API token or separate bot account is required. A local lock prevents overlapping invocations; durable checkpoints stop automatic replay after interruption.

Installation does not approve Tasks or start model calls. Polling uses model tokens, even when no Task is ready.

## Install / upgrade

Requirements: Linux, Git, Make, Python 3.11+, OpenCode 2.2.2, model access and your authenticated Atlassian MCP. Installation also needs access to the private `sowerchurch/sower-ai-guardrails` repository. If Companion is absent, Go 1.27.3+ installs pinned Companion v0.2.0.

```sh
git clone https://github.com/sowerchurch/sower-ai-factory.git
cd sower-ai-factory
make install
make check
```

Run as your normal user, never sudo. The default destination is `${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory`; use `INSTALL_DIR=/absolute/path` consistently to override it.

Unchanged factory-managed files are upgraded using a private hash manifest. Locally edited managed files cause a named conflict, not an overwrite. Operator-edited `factory/runtime.json`, credentials, existing run data/worktrees, personal OpenCode settings and Companion stores are preserved. Obsolete unchanged managed REST modules are removed; the old SQLite database remains as historical state.

Installation replaces the known old continuous service with a oneshot service and timer, without enabling polling. An active legacy service is stopped before replacement; unknown or locally edited units are not overwritten. No lingering, system-wide service, merge or deployment is enabled.

## Existing MCP and authentication

Automated polling uses your **normal OpenCode user and project configuration**, including Atlassian OAuth and project agent routing. It does not redirect `XDG_CONFIG_HOME` to the factory profile, copy tokens, or use `factory/credentials.env`. That obsolete credentials file may be removed manually if you no longer need it; installation does not delete secrets.

In your usual OpenCode session, open `/mcps`, confirm Atlassian is connected, and sign in if required. Grant the orchestrator access to Atlassian in your existing configuration if it is restricted. Model authentication must also work for the same Linux user. Installation checks are not evidence that either authentication works headlessly.

Your Jira account can perform both MCP operations and human approvals. The agent must not approve its own work or interpret its own comments as human authorization. Configure the account IDs allowed to approve Tasks; no distinct bot identity is required.

## Configure and start

Edit `<INSTALL_DIR>/factory/runtime.json`. Existing configuration is preserved; obsolete REST/bot settings are ignored by the new launcher.

- `project_dir`: the application checkout, normally `~/projetos/sower-monorepo`.
- `authorized_account_ids`: Jira account IDs permitted to approve work.
- `jira_project` / `task_type_id`: `SOW` / `10003` (Tarefa) for Sower.
- `enabled`: explicit permission to invoke the polling agent.
- `auto_approve`: explicit consent to OpenCode `--auto`, which approves tools not explicitly denied. Review effective permissions before enabling it.
- `max_runtime_seconds`: the invocation bound; the timer waits until the previous invocation finishes before its next interval.

```sh
make runtime-check
make factory-status
# After reviewing configuration, MCP access and approval policy:
make factory-once
make service-start
make service-status
journalctl --user -u sower-ai-factory.service -n 50
```

`make service-start` enables the **timer**, not a continuous daemon. `make service-stop` disables/stops the timer and stops the current service. `make service-install` only installs/reloads the units. The default interval is 60 seconds after the preceding invocation finishes; there is no catch-up queue of missed model calls.

Scheduling is defined by the timer, not the legacy `poll_seconds` setting. Old bot/token, role-file, worker-agent and attempt-count settings no longer control the MCP launcher. `allow_push: false` instructs the agent to stop at validated local artifacts rather than publish a PR.

Keep `enabled` and `auto_approve` false until ready. No live Task is selected as part of `make install` or `make check`.

## Task policy

The supplied polling instructions require:

- **Epic + Tasks only; never Subtasks or Epic execution.** Only approved Tasks with `ai-ready`, the ready status and no unresolved decision label are candidates.
- Verify attributable human approval, current linked/approved Confluence RFC, acceptance criteria, scope and dependencies through MCP. Labels alone are not authorization. Missing or ambiguous approval blocks execution.
- Reconcile saved task, worktree, branch, comments and PR before new work; keep one delivery per Task. Persist intended external actions before publishing and reconcile uncertain outcomes instead of duplicating comments/PRs.
- Follow repository `AGENTS.md`, `CLAUDE.md`, required roles and skills. Missing mandatory roles block application changes, not MCP connectivity checks. The historical `church-orchestrator.md` placeholder is not an approved role.
- Delegate implementation using existing project roles; require independent validation against the actual final commit before a draft PR. No automatic merge, deployment or production migration.
- Batch blocking questions in a dedicated numbered Jira comment, checkpoint, and stop. Require complete human answers and a renewed ready handoff before continuation; no default decisions or automatic self-approval.

The launcher enforces local exclusion, process bounds and interruption checkpoints. **The agent—not Python—performs Jira eligibility checks and publication reconciliation through MCP.** These instructions are not a deterministic Jira policy engine or OS sandbox. The normal profile may expose other MCPs/host credentials; review permissions accordingly.

## Interruption and recovery

The launcher persists intent before starting OpenCode. Failure, missing/malformed result files or interrupted execution require operator investigation; a zero process exit is not proof of task completion. A subsequent timer tick does not silently relaunch an uncertain invocation.

Inspect `make factory-status`, the private checkpoint/logs, Jira and actual worktree/process state. Use `make factory-recover REASON="what was investigated and resolved"` only after resolving uncertainty; it must not be used to bypass a surviving worker. Recovery preserves prior task/checkpoint context for reconciliation, rather than declaring success. `make factory-cancel ISSUE_KEY=SOW-123` requests cancellation of the current invocation without deleting artifacts.

Use one factory per Jira queue. Local locks cannot coordinate two PCs. Process groups do not contain detached processes or remote operations; cancellation does not prove those stopped. State is not a backup.

## Guardrails and Companion

Installation initializes the pinned [`guardrails/`](guardrails/) submodule and a separate Companion home/configuration under `<INSTALL_DIR>/companion`. Companion reuses its own clone of `sowerchurch/sower-ai-guardrails`; the pinned submodule is a read-only reference, not its writable store. Neither personal Companion state nor `~/.companion-sower` is repointed. No Companion source changes are needed.

The optional supervised launcher remains available:

```sh
make run PROJECT_DIR="$HOME/projetos/sower-monorepo"
```

Unlike automated polling, this uses the isolated factory OpenCode profile with pinned Slim configuration and optional MCPs disabled initially. It does not start the timer. Use your normal OpenCode session for existing MCP authentication; do not assume the isolated interactive profile has identical MCP grants.

## Verification limits

`make test` uses local fixtures/fake OpenCode executables; it does not call models or mutate Jira. `make check` verifies installed managed files offline, not MCP/model connectivity. Prove one intentionally approved real delivery and an interruption drill before relying on unattended operation. No token/cost accounting or external outage detector is included.

- [RFC 0018](https://sowerchurch.atlassian.net/wiki/spaces/Sower/pages/52559875)
- [Organization guardrails](https://github.com/sowerchurch/sower-ai-guardrails)
