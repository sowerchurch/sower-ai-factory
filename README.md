# Sower AI Factory

A systemd user timer asks **OpenCode to poll Jira through your existing Atlassian MCP**. No Jira REST client, API token or separate bot account is required. A local lock prevents overlapping invocations; durable checkpoints stop automatic replay after interruption.

`make install` configures, validates and starts polling. It does not approve Tasks. Polling uses model tokens, even when no Task is ready. `make check` verifies installed files without starting polling.

## Install / upgrade

Requirements: Linux, Git, Make, Python 3.11+, OpenCode 2.2.2, model access and your authenticated Atlassian MCP. Installation also needs access to the private `sowerchurch/sower-ai-guardrails` repository. If Companion is absent, Go 1.27.3+ installs pinned Companion v0.2.0.

```sh
git clone https://github.com/sowerchurch/sower-ai-factory.git
cd sower-ai-factory
make install
make check
```

Run as your normal user, never sudo. The default destination is `${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory`; use `INSTALL_DIR=/absolute/path` consistently to override it.

The approval list is empty by default. Ask an agent connected to Atlassian MCP: "Resolve the intended human approver's Jira account ID. Ask me who should approve if unclear, and verify the identity through Atlassian before returning the ID." Then run `make install APPROVAL_ACCOUNT_ID=<verified-account-id>`, or configure `authorized_account_ids` yourself. Existing nonempty approval lists and unrelated settings are preserved; no account argument is needed when a list is already configured. If neither is supplied, installation stops before activation and does not start polling.

Once an approval list is configured, installation enables headless execution, runs the installed-file check and local runtime readiness check, then enables/starts the timer. A failed check prevents the start step, but does not stop an already-running timer. Checks do not approve a Task or establish live MCP authentication.

Unchanged factory-managed files are upgraded using a private hash manifest. Locally edited managed files cause a named conflict, not an overwrite. Operator-edited `factory/runtime.json`, credentials, existing run data/worktrees, personal OpenCode settings and Companion stores are preserved. Obsolete unchanged managed REST modules are removed; the old SQLite database remains as historical state.

Installation replaces the known old continuous service with a oneshot service and timer, then configures/checks/starts polling. An active legacy service is stopped before replacement; unknown or locally edited units are not overwritten. No lingering, system-wide service, merge or deployment is enabled.

## Existing MCP and authentication

Automated polling uses your **normal OpenCode user and project configuration**, including Atlassian OAuth and project agent routing. It does not redirect `XDG_CONFIG_HOME` to the factory profile, copy tokens, or use `factory/credentials.env`. That obsolete credentials file may be removed manually if you no longer need it; installation does not delete secrets.

In your usual OpenCode session, open `/mcps`, confirm Atlassian is connected, and sign in if required. Grant the orchestrator access to Atlassian in your existing configuration if it is restricted. Model authentication must also work for the same Linux user. Installation checks are not evidence that either authentication works headlessly.

Your Jira account can perform both MCP operations and human approvals. The agent must not approve its own work or interpret its own comments as human authorization. Configure the account IDs allowed to approve Tasks; no distinct bot identity is required.

## Configuration and diagnostics

Edit `<INSTALL_DIR>/factory/runtime.json`. Existing configuration is preserved; obsolete REST/bot settings are ignored by the new launcher.

- `project_dir`: the application checkout, normally `~/projetos/sower-monorepo`.
- `authorized_account_ids`: Jira account IDs permitted to approve work.
- `jira_project` / `task_type_id`: `SOW` / `10003` (Tarefa) for Sower.
- `enabled`: explicit permission to invoke the polling agent.
- `auto_approve`: explicit consent to OpenCode `--auto`, which approves tools not explicitly denied. Review effective permissions before enabling it.
- `max_runtime_seconds`: the invocation bound; the timer waits until the previous invocation finishes before its next interval.

```sh
PROFILE="${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory" # Adjust for a custom INSTALL_DIR.
PYTHONPATH="$PROFILE/lib" python3 -P -m sower_factory --config "$PROFILE/factory/runtime.json" doctor
PYTHONPATH="$PROFILE/lib" python3 -P -m sower_factory --config "$PROFILE/factory/runtime.json" status
systemctl --user status sower-ai-factory.timer sower-ai-factory.service
journalctl --user -u sower-ai-factory.service -n 50
```

`make install` enables the **timer**, not a continuous daemon. To disable/stop the timer and stop the current service, run `python3 scripts/service.py stop --profile "$PROFILE"`. The default interval is five minutes after the preceding invocation finishes; there is no catch-up queue of missed model calls.

Scheduling is defined by the timer, not the legacy `poll_seconds` setting. Old bot/token, role-file, worker-agent and attempt-count settings no longer control the MCP launcher. `allow_push: false` instructs the agent to stop at validated local artifacts rather than publish a PR.

For preparation without activation, run `python3 scripts/install.py install` (add `--destination /absolute/path` for a custom installation). `make check` does not select Tasks; `make install` starts the timer, which may immediately invoke OpenCode and process an already approved Task.

## AI-assisted setup prompt

Paste this into your normal OpenCode session to finish setup or investigate a blocked invocation:

```text
Configure and verify ~/projetos/sower-ai-factory for this Linux user using the
existing OMO Slim orchestrator and authenticated Atlassian MCP. Do not introduce
a separate/legacy church orchestrator, bot account, Jira REST client or API token.

1. Read README.md, the installed factory/runtime.json, checkpoint and the latest
   factory service logs. Preserve personal OpenCode settings, Companion stores,
   credentials, application changes and all existing run/worktree artifacts.
2. Ask me who the intended human approver is if unclear. Through Atlassian MCP,
   resolve and verify their account ID, inspect SOW's actual Task
   type and workflow status names, and read RFC 0018 page 52559875. Never infer
   workflow statuses from board column names or copy obsolete runtime defaults.
3. Configure the installed approval list if empty; preserve an existing custom
   list unless I approve changing it. Use OMO Slim's existing orchestrator and
   project-specific routing. Inspect AGENTS.md/CLAUDE.md and native executor
   definitions. If stale legacy role references conflict with current routing,
   explain the smallest correction and obtain approval before editing application
   repository instructions. Do not invent placeholder role definitions.
4. Check model/MCP access with read-only requests. Confirm that the configured
   ready status is accepted by Jira. Diagnose blocked or interrupted checkpoints;
   do not delete state, clear recovery, duplicate a worker or replay uncertain
   external actions without investigating and obtaining recovery approval.
5. Run python3 scripts/install.py install, then make check. Run the documented
   runtime doctor after configuration is ready. Fix only approved
   setup/configuration problems. Report what each check establishes and what
   remains unverified. Never print or commit credentials or OAuth state.
6. Ask before starting polling if I have not explicitly authorized activation in
   this conversation. Once authorized and prerequisites are satisfied, use
   make install (configure/check/start), then verify timer state and the first
   completed structured result—not just process startup. If already running,
   inspect it without creating another dispatcher.

Setup permission is not Task approval. Only explicitly human-approved ai-ready
Tasks may execute; never dispatch Epics/Subtasks, self-approve, merge, deploy,
run production migrations, or broaden scope. Report blockers honestly rather
than bypassing guards. End with configured values (no secrets), checks performed,
timer/last-run state, and any remaining human decisions.
```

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

Inspect runtime `status` (command above), the private checkpoint/logs, Jira and actual worktree/process state. In that command, replace `status` with `recover --reason "what was investigated and resolved"` only after resolving uncertainty; recovery must not bypass a surviving worker. Recovery preserves prior task/checkpoint context for reconciliation, rather than declaring success. Replace `status` with `cancel SOW-123` to request cancellation of the current invocation without deleting artifacts.

Use one factory per Jira queue. Local locks cannot coordinate two PCs. Process groups do not contain detached processes or remote operations; cancellation does not prove those stopped. State is not a backup.

## Guardrails and Companion

Installation initializes the pinned [`guardrails/`](guardrails/) submodule and a separate Companion home/configuration under `<INSTALL_DIR>/companion`. Companion reuses its own clone of `sowerchurch/sower-ai-guardrails`; the pinned submodule is a read-only reference, not its writable store. Neither personal Companion state nor `~/.companion-sower` is repointed. No Companion source changes are needed.

The optional supervised launcher remains available:

```sh
python3 scripts/launch.py --project-dir "$HOME/projetos/sower-monorepo"
```

Unlike automated polling, this uses the isolated factory OpenCode profile with pinned Slim configuration and optional MCPs disabled initially. It does not start the timer. Use your normal OpenCode session for existing MCP authentication; do not assume the isolated interactive profile has identical MCP grants.

## Verification limits

`python3 -m unittest discover -s tests` uses local fixtures/fake OpenCode executables; it does not call models or mutate Jira. `make check` verifies installed managed files offline, not MCP/model connectivity. Prove one intentionally approved real delivery and an interruption drill before relying on unattended operation. No token/cost accounting or external outage detector is included.

- [RFC 0018](https://sowerchurch.atlassian.net/wiki/spaces/Sower/pages/52559875)
- [Organization guardrails](https://github.com/sowerchurch/sower-ai-guardrails)
