#!/usr/bin/env bash
# Runs on the machine before every command. offload syncs it to <workdir>/.offload/ and calls
#   env OFFLOAD_JOB=... OFFLOAD_ROOT=... OFFLOAD_PAYLOAD=... [OFFLOAD_SUBDIR OFFLOAD_NODE OFFLOAD_PM OFFLOAD_GIT
#       OFFLOAD_INSTALL_DIR OFFLOAD_INSTALL OFFLOAD_FINGERPRINT OFFLOAD_ENV_FILE] bash bootstrap.sh CMD...
# Setup output goes to stderr, so stdout carries only the command's own output.
set -euo pipefail
# A failure before the command is offload's (setup), not the command's: exit 125, not the
# installer's own code, so a broken install never reads as a failing test.
trap 'echo "offload: setup failed (exit $?)" >&2; exit 125' ERR

# The process group, so offload can stop the command if it is interrupted on the laptop.
mkdir -p /tmp/offload-jobs && ps -o pgid= $$ | tr -d ' ' >"/tmp/offload-jobs/$OFFLOAD_JOB"

# Variables from $OFFLOAD_ENV_COMMAND on the laptop, one KEY=VALUE per line. Passed through `env`,
# since a key such as npm_config_//host/:_authToken is not a valid shell name for `export`.
extra=()
[ -z "${OFFLOAD_ENV_FILE:-}" ] || mapfile -t extra <"$OFFLOAD_ENV_FILE"

# Setup runs one at a time per machine: parallel calls would install into the same folders.
exec 8>/tmp/offload-setup.lock
flock 8

# Same Node as the laptop.
if [ -n "${OFFLOAD_NODE:-}" ]; then
  nd=/opt/node-$OFFLOAD_NODE-linux-x64
  if [ ! -d "$nd" ]; then
    # Checked against nodejs.org's SHASUMS256 and moved into place only when complete, so an
    # interrupted download never leaves a half-extracted Node that looks installed.
    echo "offload: installing node $OFFLOAD_NODE" >&2
    tmp=$(mktemp -d /opt/.node-XXXXXX)
    tarball=node-$OFFLOAD_NODE-linux-x64.tar.xz
    curl -fsSL -o "$tmp/$tarball" "https://nodejs.org/dist/$OFFLOAD_NODE/$tarball"
    curl -fsSL "https://nodejs.org/dist/$OFFLOAD_NODE/SHASUMS256.txt" | grep " $tarball\$" | (cd "$tmp" && sha256sum -c --status)
    tar -xJf "$tmp/$tarball" -C "$tmp"
    mv "$tmp/node-$OFFLOAD_NODE-linux-x64" "$nd"
    rm -rf "$tmp"
  fi
  export PATH=$nd/bin:$PATH
fi
export PATH=$OFFLOAD_PAYLOAD/bin:$PATH

if [ -n "${OFFLOAD_GIT:-}" ]; then
  git config --global safe.directory '*' # rsync keeps the laptop's file owner
fi

# Install dependencies when the lockfile, the install command or a tool version changed.
if [ -n "${OFFLOAD_INSTALL:-}" ]; then
  state=${XDG_CACHE_HOME:-$HOME/.cache}/offload/$(basename "$OFFLOAD_ROOT")-${OFFLOAD_INSTALL_DIR//\//_}
  want="$OFFLOAD_FINGERPRINT ${OFFLOAD_PM:-} ${OFFLOAD_NODE:-}"
  if [ "$(cat "$state" 2>/dev/null)" != "$want" ]; then
    cd "$OFFLOAD_ROOT/$OFFLOAD_INSTALL_DIR"
    if [ -n "${OFFLOAD_PM:-}" ] && [ "$(${OFFLOAD_PM%@*} -v 2>/dev/null)" != "${OFFLOAD_PM#*@}" ]; then
      npm i -g -s "$OFFLOAD_PM" >&2
    elif [ -n "${OFFLOAD_PM_NAME:-}" ] && ! command -v "$OFFLOAD_PM_NAME" >/dev/null; then
      npm i -g -s "$OFFLOAD_PM_NAME" >&2 # not on the laptop either: latest
    fi
    echo "offload: installing dependencies: $OFFLOAD_INSTALL" >&2
    env -- "${extra[@]}" bash -c "$OFFLOAD_INSTALL" >&2
    mkdir -p "${state%/*}" && echo "$want" >"$state"
  fi
  venv=$OFFLOAD_ROOT/$OFFLOAD_INSTALL_DIR/.venv/bin
  [ ! -d "$venv" ] || export PATH=$venv:$PATH
fi

exec 8>&- # release the setup lock; the command must not hold it
trap - ERR
cd "$OFFLOAD_ROOT/${OFFLOAD_SUBDIR:-}"
exec env -- "${extra[@]}" "$@"
