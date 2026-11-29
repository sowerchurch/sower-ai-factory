# Sower AI Factory

Local OpenCode factory with Sower guardrails, an isolated Companion store, approved Jira polling, durable SQLite run records and an opt-in systemd user service. **Installation does not authorize execution or start the service.** Jira issues are never created automatically.

## Install

Prerequisites: Linux, Git, Make, Python 3.11+, network access and Git access to the private `sowerchurch/sower-ai-guardrails` repository. If Companion is not already installed, Go **1.27.3+** is also required to install pinned Companion **v0.2.0**. Manual and automated execution require OpenCode **2.2.2** on PATH. This is the version checked during setup; other releases have not been validated. Optional draft-PR publication additionally requires authenticated `gh` and Git push access.

```sh
git clone https://github.com/sowerchurch/sower-ai-factory.git
cd sower-ai-factory
make install
make check
```

Run as your normal user, never with sudo. Installation defaults to `${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory`. Override it with `make install INSTALL_DIR=/absolute/private/path`.

Configuration files are created privately. Re-running `make install` upgrades unchanged factory-managed files from earlier releases and preserves identical files. Locally modified managed files are named as conflicts and left untouched; the editable runtime configuration is always preserved. Installation does not edit your personal OpenCode profile or start services. It uses your existing Git credentials; it does not set up authentication.

### Guardrails and Companion

`make install` also:

1. Initializes the pinned [`guardrails/`](guardrails/) Git submodule from [`sowerchurch/sower-ai-guardrails`](https://github.com/sowerchurch/sower-ai-guardrails).
2. Reuses Companion on PATH, or installs `github.com/repocompanion/companion/cmd/companion@v0.2.0` into the factory profile's `companion/bin` directory.
3. Initializes a separate Companion home and configuration under the factory profile's `companion` directory, using the organization repository's GitHub remote.

The submodule is a local, pinned reference. Companion manages its **own clone**, changesets and PRs independently; it does not use the submodule as its writable store. Updating the submodule does not update Companion's mirror, or vice versa. Neither your personal Companion store nor the previously initialized `~/.companion-sower` store is repointed.

Installation now requires network access and may leave completed setup steps behind if a later download or initialization fails. Resolve the error and rerun; do not delete or overwrite a conflicting store. `make check` remains an offline configuration-template comparison, not a Companion health check.

You can alternatively fetch the submodule at clone time:

```sh
git clone --recurse-submodules https://github.com/sowerchurch/sower-ai-factory.git
```

## Manual activation

```sh
make run PROJECT_DIR="$HOME/projetos/sower-monorepo"
```

Use the same `INSTALL_DIR` override if supplied at install time. The launcher checks the OpenCode version and profile, then starts `opencode --standalone` in the explicit project directory. It sets `XDG_CONFIG_HOME`, `OPENCODE_CONFIG_DIR` and the absolute guardrail-instructions path. First activation may download the pinned plugin.

This is **configuration lookup separation, not a security sandbox**. Project, ancestor and system configuration, credentials, caches and saved state can still apply. Shell commands execute with your host authority. Automated execution requires an explicit permission opt-in and restricted credentials; path checks and prompts cannot contain a malicious worker.

## What is configured

- OpenCode V2 configuration and pinned `oh-my-opencode-slim@3.0.6`.
- OpenAI model mapping: orchestrator GPT-6.1 Sol medium; oracle GPT-6.1 Terra high; explorer GPT-6.1 Terra medium; designer/fixer GPT-6 Luna medium. Each operator needs provider access and authentication.
- Slim automatic installation updates disabled (`autoUpdate: false`); update checks may still occur. Optional observer/council disabled.
- All optional MCP servers disabled initially, specialist MCP grants empty, and Slim built-in context7/gh_grep disabled.
- Approval required for shell commands, edits and external-directory access; operational MCP deny rules and sudo/git-push policy denies. These patterns are not an exhaustive dangerous-command detector.
- Guardrails for Ponytail scope, Epic + Tasks only (no Subtasks), task/RFC review, independent validation, batched blocking questions and human-approved uncertain recovery. The separate runner coordinates these workflows; prompts alone do not enforce them.

## MCPs we will use

| MCP | Purpose | Usage |
| --- | --- | --- |
| **Atlassian** | Jira Epics and Tasks, blocking questions and execution summaries; Confluence RFCs and requirements. | Core coordination integration, granted to the orchestrator. |
| **GitHub** | Repository inspection, pull requests, code reviews and CI results. | Enable when repository/PR work requires it. |
| **[Companion](https://repocompanion.com/)** | Shared project documentation, architecture decisions, standards and implementation guidance. | Enable for shared-documentation and guidance workflows. |
| **Supabase** | Inspect database schema, logs and advisories; support explicitly approved database work. | Optional, task-specific access; prefer local development. |
| **Better Stack** | Investigate logs, metrics, traces, errors, monitors and incidents. | Optional, for observability and incident investigation. |

These are the planned integrations, not connections established by `make install`. All ship disabled; enable only the servers needed for the approved task and grant access explicitly. Jira and Confluence use the same Atlassian MCP. Production changes require separate approval.

### MCP onboarding

Templates include disabled definitions for Atlassian, GitHub, Supabase, Better Stack and local Companion. No credentials, private endpoint details or developer-specific absolute binary paths are included.

For Jira/RFC work:

1. Enable Atlassian in the **installed profile**.
2. Grant only `atlassian` to the orchestrator through its Slim `mcps` list; leave coding workers without those grants.
3. Use `/mcps` in the private OpenCode session to authenticate, then confirm connection status. Never commit tokens or share OAuth files.

MCP calls still require approval by default. The factory launcher supplies the Companion executable and isolated home/configuration paths to its MCP definition. Companion remains disabled until deliberately enabled in the installed profile; installing it does not connect the MCP or grant any agent access. Use `make run` so those paths are available, rather than attaching to your personal store. Better Stack has an intentionally invalid placeholder URL; replace it with an independently obtained endpoint before enabling it. Supabase has no copied project query. GitHub, Supabase and Better Stack permissions remain denied until explicitly reviewed; enabling a server alone does not grant access. Do not enable production access for routine coding.

`make check` compares managed installed files against the shipped versions. The runtime JSON configuration is operator-editable and preserved. The installer records managed-file hashes in a private `.install-manifest.json`; known older factory releases are also recognized for the first upgrade. Deliberate OpenCode configuration changes appear as drift and are never silently overwritten. Resolve the named local conflict manually; there is no force flag.

## Local runner configuration

The runtime uses **direct Jira/Confluence Cloud REST requests**, not model calls or MCP OAuth, for polling and publication. MCPs remain optional for interactive work. Configure a dedicated, least-privileged Jira account and an email/API-token credential compatible with your site's REST URL; never commit credentials or give them to coding workers. Gateway-only scoped tokens requiring `api.atlassian.com/ex/...` URLs are not supported by this site-origin adapter.

The installed runtime configuration is `<INSTALL_DIR>/factory/runtime.json`. It ships with `enabled: false`, no authorized human account IDs and no executable project selected. Configure:

- `project_dir`, `profile_dir` and `state_dir`: absolute application checkout, factory profile and durable local state paths.
- `task_type_id`: the site's actual **Task** issue-type ID; Epics and Subtasks are never eligible.
- `bot_account_id` and `authorized_account_ids`: Jira account IDs, not display names. The bot must not authorize itself.
- `statuses`: actual Jira status names, not board column names. Transitions are discovered for each issue.
- `allowed_paths`: approved application subtrees; shared contracts require explicit configuration and task scope.
- `role_file`: the repository-required orchestrator definition. The currently referenced `~/.claude/agents/church-orchestrator.md` must exist; the runner does not invent missing roles.
- `poll_seconds`, `max_runtime_seconds`, `max_attempts`: polling and execution bounds. Start with 60-second polling and one worker.
- `auto_approve`: explicit consent to headless OpenCode `--auto` execution. This approves tools not explicitly denied; review effective project/system permissions first.
- `implementation_agent` / `validator_agent`: separate fresh invocations. The default validator is `fixer`, instructed to review/run checks without editing the repository and to write only its result JSON. A strictly read-only agent such as `oracle` cannot write that result file.
- `allow_push`: opt-in for bridge-owned branch pushes and draft PR publication. Keep false while proving the workflow; no automatic merge or deployment.

Set `JIRA_EMAIL` and `JIRA_API_TOKEN` in your shell for manual commands. For systemd, create `<INSTALL_DIR>/factory/credentials.env` with those environment assignments and restrict it to your user (`chmod 600`). This file is not shipped or generated with secrets. Model/GitHub authentication must also be available to the service user; a shell session's environment is not automatically inherited by systemd.

Keep `enabled` false until local checks, authorization policy, credentials, mandatory roles and model access are ready. Installation alone does not prove any of these prerequisites.

### Check and activate explicitly

```sh
make check
make runtime-check
make factory-status
```

`runtime-check`/`doctor` reports missing runtime prerequisites; it does not authorize a Task. Correct the reported blockers before setting `enabled` and `auto_approve` to true. First prove one intentionally approved Task with `make factory-once` before running continuously.

```sh
make service-install   # Writes the user unit and reloads systemd; does not start it
make service-start     # Explicitly enables and starts the user service
make service-status
journalctl --user -u sower-ai-factory.service -n 50
make service-stop      # Explicitly disables and stops it
```

Apply the same `INSTALL_DIR=/absolute/path` override to every command if you used one at installation. After pulling a release, rerun `make install` to upgrade unchanged managed files, then `make check`. User-modified managed files require manual conflict resolution; alternatively use a new `INSTALL_DIR` for a side-by-side installation. Credentials, runtime settings, Companion state and run/worktree data are not replaced. Never point two installations at the same Jira queue simultaneously.

To request cancellation without deleting the worktree:

```sh
make factory-cancel ISSUE_KEY=SOW-123
```

### Human handoff

Only configured Tasks in the ready status with `ai-ready` and without `ai-needs-decision` can be considered. Labels are **not proof of authorization**. The runner additionally requires an unedited, versioned JSON command from an allowlisted human, binding the issue scope, RFC version, baseline, allowed paths and acceptance criteria.

Use the runtime's `approval-template` command to generate a current scope digest before posting the approval comment. Its prefix is `AI-FACTORY/1` on its own line, followed by a JSON object. Do not replace this contract with a plain “approved” comment.

```sh
PROFILE="${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory"
PYTHONPATH="$PROFILE/lib" python3 -P -m sower_factory \
  --config "$PROFILE/factory/runtime.json" approval-template SOW-123
```

Review/fill the RFC ID/version, exact existing Git baseline, approved paths and concrete acceptance criteria before an authorized human posts the command. Do not use template placeholders as approval.

Blocking questions are posted in a separate numbered decision round. An authorized `answers` command must cover every question; a later `resume` command must reference that round and the answer comment IDs. The human must also restore ready status and `ai-ready`, removing `ai-needs-decision`. Comments alone never trigger work. Scope or RFC changes invalidate stale handoffs.

Post one complete answer comment for each round (replace the sample values):

```text
AI-FACTORY/1
{"action":"answers","issue":"SOW-123","round":"<round-id>","answers":{"Q1":"<explicit answer>"}}
```

Then post a separate, later handoff referencing that comment's ID:

```text
AI-FACTORY/1
{"action":"resume","issue":"SOW-123","round":"<round-id>","answer_ids":["<answer-comment-id>"],"scope_digest":"<approved-digest>"}
```

The latest authorized answer must be complete and match the referenced comment; newer conflicting answers and edited/deleted accepted handoffs block continuation/publication. Changes to shared architecture still require RFC approval.

### Persistence and recovery

The dispatcher holds a local lifetime lock and persists claims before consuming the handoff or launching a worker. Each issue has one durable run, branch and isolated worktree. Implementation and a separate validator run serially; validation is bound to the actual committed candidate.

After interruption, the service reconciles saved process identity and artifacts before polling new work. Confirmed active work is monitored without launching a duplicate. Unknown/interrupted work waits for an explicit recovery decision; missing worktrees, conflicting records and uncertain external publications are not silently reset or replayed. Cancellation preserves artifacts. A stopped service/PC may leave the last Jira snapshot stale—it is not a live-health guarantee.

Recovery uses an authorized, unedited command plus the same ready label/status handoff:

```text
AI-FACTORY/1
{"action":"recover","issue":"SOW-123","run_id":"<run-id>","decision":"validate","scope_digest":"<approved-digest>"}
```

Decisions are `resume`, `validate` or `abandon`; abandonment preserves files. A spawn interrupted before process identity was persisted additionally requires `"quiescence_confirmed": true` and a nonempty `"investigation"` explaining how the operator established no worker remains. This is an explicit human reconciliation, not an automatic retry. A recorded process group that is still active or of unknown ownership continues to block the queue regardless of an attestation.

Unknown outcomes creating a Jira comment or PR are searched by durable run marker; an absent match after a timeout is not proof that nothing was created. If the outcome remains ambiguous, investigate/reconcile the external artifact and local run record rather than deleting state or repeatedly posting. The runner never uses a retry counter as duplicate protection.

Use **one dispatcher per Jira queue**, even on different PCs: local SQLite/locks do not coordinate two machines. State is not a backup. Save worktrees and state through your normal secure backup procedure; do not publish private logs or credentials.

## Scope and checks

There is no public inbound endpoint, external outage detector, failover, automatic merge, deployment or production migration. The user service starts with the user session; starting before login requires a deliberate operator decision about lingering and credential availability. The installer never enables lingering.

`make test` runs local checks with temporary SQLite databases/Git repositories, fake Jira/GitHub responses and local fake worker processes, without starting OpenCode, contacting MCPs or authenticating. These checks cover task/decision flows, recovery and duplicate protection, cancellation, scoped candidates and service rendering—not live model/MCP availability or end-to-end agent behavior.

Before unattended use, prove one real approved delivery, model authentication/result-file writing, Jira permissions/status mappings and a restart/cancellation drill. Agent lifecycle JSON schemas are deliberately not guessed: snapshots report observed process state, not fabricated specialist activity. Validation commands/results are independently reported by the validator; the bridge separately verifies Git candidate identity and scope, not the truth of every reported test. Runtime/attempt limits are enforced, but there is no token/cost accounting or OS sandbox.

Cancellation verifies local process-group identity and quiescence; it cannot guarantee that detached processes or remote tool operations have stopped. Investigate uncertain external work before authorizing recovery.

## References

- [Bootstrap architecture and trade-offs](https://github.com/sowerchurch/sower-ai-guardrails/blob/main/projects/sowerchurch/sower-ai-factory/architecture.md) — historical setup snapshot; current runner behavior is documented above.
- [Governing RFC 0018](https://sowerchurch.atlassian.net/wiki/spaces/Sower/pages/52559875)
