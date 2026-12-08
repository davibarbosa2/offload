# offload

Run your repo's heavy commands on a disposable remote machine, as if they ran locally.

```bash
offload run pnpm test
```

offload syncs your working tree, uncommitted changes included, to a remote machine. It installs dependencies when the lockfile changed and runs the command from the same folder. Output streams back, and the exit code is the command's own. The machine starts on first use and is released after a few idle minutes.

## Why

Coding agents run test suites, typechecks and builds all day. With several agents working in parallel, those runs compete for the same laptop, and everything slows down, the editor included. offload moves the heavy runs to a remote machine and leaves the quick ones local.

The first backend is **Google Colab**. A paid Colab plan gives you 8-vCPU / 50 GB machines by the hour, billed in compute units you already pay for.

## Install

Download a binary for Linux or macOS from [Releases](https://github.com/davibarbosa2/offload/releases), or build it with Go:

```bash
go install github.com/davibarbosa2/offload@latest
```

offload runs on Linux and macOS. On Windows, use it inside WSL.

For the Colab backend you also need:

- the official Colab CLI: `uv tool install google-colab-cli`, then run `colab sessions` once to sign in;
- a paid Colab plan with a positive compute-unit balance (Colab only allows SSH then);
- an SSH key (`~/.ssh/id_ed25519.pub`) and rsync ≥ 3.2.3 (macOS: `brew install rsync`).

Check everything with:

```bash
offload doctor
```

## Use

```bash
offload run pnpm typecheck
offload run 'pnpm lint && pnpm test'     # one quoted argument runs through bash
offload run --pull pnpm format           # bring back the files the command changed
offload run --git ./script-that-reads-git
offload forward 3000                     # localhost:3000 → port 3000 on the machine
offload status                           # running machines and balance
offload stop                             # release the machine now
```

offload runs inside a git work tree and sends the files git sees. It refuses to run outside git, or when the work tree is your home directory. The command runs from the same subfolder, so `cd packages/web && offload run pnpm test` works in a monorepo. If you press Ctrl-C or stop offload with SIGTERM, the remote command stops too (`kill -9` cannot be caught, so the remote command keeps running until the connection closes).

### One machine per agent

Every call uses the machine named `default`. Give each agent or thread its own machine so their runs do not share a CPU:

```bash
OFFLOAD_SESSION=agent-1 offload run pnpm test
```

Colab allows 5 running machines per account. Past that, or when Colab has no machine to give (HTTP 503), offload reuses one of its own running machines and says so. offload names its machines `offload-<session>` at the backend and never uses or stops any other.

If your agent harness exposes a per-thread id, let offload name machines after it instead:

```bash
export OFFLOAD_SESSION_FROM=MY_HARNESS_THREAD_ID   # machine "s-<hash of its value>"
```

### Teach your agent

`offload skill` prints a `SKILL.md` that tells coding agents when to offload and when to stay local. Install it where your agent reads skills, for example:

```bash
mkdir -p ~/.claude/skills/offload && offload skill > ~/.claude/skills/offload/SKILL.md
```

## How it works

```
laptop                                     machine (Colab VM)
──────                                     ──────────────────
offload run pnpm test
  ├─ ssh ControlMaster ──────────────────▶ created on first use
  │    ProxyCommand: colab ssh --proxy-mode --rm
  ├─ rsync working tree ─────────────────▶ /content/w/<repo>-<hash>/
  ├─ rsync bootstrap + shims ────────────▶ /content/w/.offload/
  └─ ssh: bootstrap.sh pnpm test ────────▶ same Node and pnpm versions as the laptop
       ◀── stdout, stderr, exit code        install if the lockfile changed, then run
```

- **One connection per machine.** Each call reuses an OpenSSH ControlMaster, so a call costs one rsync and one remote command, about 2–3 s on top of the command.
- **No idle timer or daemon.** `ControlPersist` closes the shared connection after `--idle` with no command running. The Colab ProxyCommand (`colab ssh --rm`) then stops the VM. If the laptop sleeps or disconnects, the VM goes away too. Nothing is left running.
- **Dependencies install only when needed.** The bootstrap installs when the lockfile, the install command or a tool version changes. It detects pnpm, bun, yarn, npm, uv, poetry and pip, using the lockfile nearest to the folder you run from.
- **Postgres and Redis without Docker.** Colab has no Docker. A `docker` shim on the machine runs `docker compose up|down|exec` and `docker run` for postgres and redis images as native services on the same ports, so integration tests run unchanged.

## Configure

| Flag | Environment | `.offload.toml` | Default |
|---|---|---|---|
| `-s, --session` | `OFFLOAD_SESSION` | | `$OFFLOAD_SESSION_FROM`, then `default` |
| `--vm` | `OFFLOAD_VM` | `vm` | `cpu` |
| `--idle` | `OFFLOAD_IDLE` | | `20m` |
| `--backend` | `OFFLOAD_BACKEND` | `backend` | `colab` |
| | | `setup` | detected from the lockfile |
| | `OFFLOAD_SHIMS` | | extra folders of executables to put first on the machine's PATH |
| | `OFFLOAD_ENV_COMMAND` | | a command run on the laptop, from the repo root, before each `run`; each `KEY=VALUE` line it prints is set on the machine for the install and the command |

Defaults for every repo go in `~/.config/offload/config.toml`, using the same variable names. Precedence is flag, then environment, then the repo's `.offload.toml`, then `config.toml`. A repo's `.offload.toml` cannot pick a GPU or TPU machine, since those bill far more; only `--vm`, `OFFLOAD_VM` or `config.toml` can:

```toml
OFFLOAD_VM = "high-mem"
OFFLOAD_SESSION_FROM = "MY_HARNESS_THREAD_ID"
OFFLOAD_SHIMS = "~/offload-shims"
OFFLOAD_COLAB_REGIONS = "us"
```

`OFFLOAD_ENV_COMMAND` hands the machine credentials that only the laptop can get, such as a short-lived token for a private package registry. The values travel in a file readable only by its owner, never on a command line. A repo's `.offload.toml` cannot set it, since that would let a repo run code on your laptop.

The Colab backend takes these machine types: `cpu`, `high-mem` (8 vCPU, 50 GB), `gpu:T4`, `gpu:L4`, `gpu:A100`, `tpu:v5e1`. You can combine them with `+`, as in `gpu:A100+high-mem`. `OFFLOAD_COLAB_REGIONS="us"` makes offload recreate a new VM until it lands in a matching region.

## Backends

A backend only provisions machines that are reachable over SSH, and releases a machine when its connection closes. offload handles the rest: sync, setup, run and cleanup. See [`internal/backend/backend.go`](internal/backend/backend.go). Colab is the only backend so far.

## License

MIT
