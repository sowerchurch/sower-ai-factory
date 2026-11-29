# Sower AI Factory setup

Portable, supervised OpenCode setup based on the Sower developer profile, with Sower guardrails and an isolated Companion documentation store. **This repository does not implement the Jira poller, recovery bridge, database or systemd services described in RFC 0018.** No Jira issues are created or modified.

## Install

Prerequisites: Linux, Git, Make, Python 3.11+, network access and Git access to the private `sowerchurch/sower-ai-guardrails` repository. If Companion is not already installed, Go **1.27.3+** is also required to install pinned Companion **v0.2.0**. Manual launch additionally requires OpenCode **2.2.2** on PATH. This is the version checked during setup; other releases have not been validated.

```sh
git clone https://github.com/sowerchurch/sower-ai-factory.git
cd sower-ai-factory
make install
make check
```

Run as your normal user, never with sudo. Installation defaults to `${XDG_CONFIG_HOME:-$HOME/.config}/sower-ai-factory`. Override it with `make install INSTALL_DIR=/absolute/private/path`.

Configuration files are created privately. Existing identical files are preserved; conflicting files cause failure without replacement. Installation does not edit your live OpenCode profile or start services. It uses your existing Git credentials; it does not set up authentication.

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

This is **configuration lookup separation, not a security sandbox**. Project, ancestor and system configuration, credentials, caches and saved state can still apply. Review effective permissions before approving tools. Shell commands execute with your host authority; this profile is not unattended-ready.

## What is configured

- OpenCode V2 configuration and pinned `oh-my-opencode-slim@3.0.6`.
- OpenAI model mapping: orchestrator GPT-6.1 Sol medium; oracle GPT-6.1 Terra high; explorer GPT-6.1 Terra medium; designer/fixer GPT-6 Luna medium. Each operator needs provider access and authentication.
- Slim automatic installation updates disabled (`autoUpdate: false`); update checks may still occur. Optional observer/council disabled.
- All optional MCP servers disabled initially, specialist MCP grants empty, and Slim built-in context7/gh_grep disabled.
- Approval required for shell commands, edits and external-directory access; operational MCP deny rules and sudo/git-push policy denies. These patterns are not an exhaustive dangerous-command detector.
- Guardrails for Ponytail scope, Epic + Tasks only (no Subtasks), task/RFC review, independent validation, batched blocking questions and human-approved uncertain recovery. These instructions do not implement a runner.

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

`make check` compares installed files against the templates. Deliberate local configuration changes appear as drift, and the installer refuses to overwrite them. Compare and update manually; there is no force flag.

## Scope and checks

There is no background factory service in this release. Waiting-question polling, durable run claims, Jira publication and restart reconciliation remain future implementation work. Separate local state on two PCs cannot prevent duplicate execution; an eventual runner will initially require one dispatcher per queue. No automatic merge, deployment or production migration.

`make test` runs lightweight local checks without starting OpenCode, contacting MCPs or authenticating. These checks do not prove live model/MCP availability or end-to-end agent behavior.

## References

- [Architecture and trade-offs](https://github.com/sowerchurch/sower-ai-guardrails/blob/main/projects/sowerchurch/sower-ai-factory/architecture.md)
- [Governing RFC 0018](https://sowerchurch.atlassian.net/wiki/spaces/Sower/pages/52559875)
