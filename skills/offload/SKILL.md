---
name: offload
description: Run heavy repo commands (full test suites, typecheck, builds, integration tests with Postgres/Redis) on a disposable remote machine instead of the local one, with output and exit code as if local. Use when a command takes more than a few seconds or loads the machine, especially with several agents working in parallel.
---

# offload

`offload run <command>` syncs the current repo to a remote machine and runs the command there from the same subfolder. Uncommitted changes go along; `.git` and `.gitignore`d files do not. It installs dependencies when the lockfile changed and streams the output back. The exit code is the command's own. Exit code `125` means offload itself failed, including a failed dependency install on the machine, and its message says why.

## When to use it

- **Offload:** full test suites, test folders, typecheck, type-aware lint, builds, integration tests.
- **Run locally:** one test file, a quick red/green loop, anything under ~5 s (each call adds ~2–3 s of sync), and anything that needs a private network or VPN. The remote machine cannot reach those.

## Usage

```bash
offload run pnpm typecheck
offload run 'pnpm lint && pnpm test'   # one quoted argument runs through bash
offload run --pull pnpm format         # bring back files the command changed
offload run --git ./script-using-git   # also send git history (clones and worktrees)
offload forward 3000 5173              # localhost:3000 here → machine; Ctrl-C closes
offload status                         # running machines, account balance
offload stop                           # release the machine now
```

- **Give each agent its own machine.** Set `OFFLOAD_SESSION` (or `-s NAME`) to a name unique to your thread or task, so parallel agents do not share a CPU. Without it, every call uses the machine `default`, unless the user configured `OFFLOAD_SESSION_FROM` to derive one per thread (check with `offload status`).
- The first call starts the machine (~10–30 s) and installs dependencies. Later calls reuse both.
- The machine is released after `OFFLOAD_IDLE` (default `20m`) with no command running, or when this computer disconnects. A released machine loses its state, and the next call starts a fresh one.
- If you interrupt `offload` (Ctrl-C, SIGTERM, a tool timeout), the remote command is killed too. `kill -9` cannot be caught.
- The remote machine has no Docker. A built-in `docker` shim serves `docker compose up|down|exec` and `docker run` for **postgres** and **redis** images, as native services on the same ports. Other images fail with a clear message. Run those locally.
- Ignored files are not synced. Generate them inside the command: `offload run 'pnpm codegen && pnpm test'`.
- Commands that read git history (`--changed`, `git diff`) need `--git`, in clones and in git worktrees: `offload run --git pnpm vitest run --changed origin/main`. The first `--git` call on a machine sends the whole history; later calls send only what changed.

## Troubleshooting

- Setup errors: run `offload doctor`.
- Connection dropped mid-command (exit 255): run the command again once.
- Wrong dependency install on the machine: set `setup = "<install command>"` in `.offload.toml` at the repo root.
