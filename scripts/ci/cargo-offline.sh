#!/usr/bin/env bash
# Lets cargo skip the crates.io index update when the restored rust-cache already holds
# everything Cargo.lock needs (Windows runners spent 12-18 s on "Updating crates.io index"
# on every build even with a full cache match).
#
#   cargo-offline.sh probe <cargo-workspace-dir> <target-triple>
#       Resolves Cargo.lock offline for <target-triple>. On success, writes `[net] offline = true`
#       to $CARGO_HOME/config.toml, so only cargo goes offline: tools that download on their
#       own (the Tauri bundler's NSIS / WiX) are not affected. Does nothing if that file exists.
#
#   cargo-offline.sh run <command...>
#       Runs the command; if it fails while cargo is offline, removes the offline setting and
#       runs it once more online. A cache that resolves but still misses something costs a
#       retry, never a failed build.
#
#   cargo-offline.sh online
#       Removes the offline setting (end of job, before rust-cache's own post step runs cargo).
set -euo pipefail

cargo_home="${CARGO_HOME:-$HOME/.cargo}"
# Git Bash on Windows runners: CARGO_HOME is a `C:\...` path.
if command -v cygpath >/dev/null 2>&1; then
  cargo_home="$(cygpath -u "${cargo_home}")"
fi
config="${cargo_home}/config.toml"
marker="${cargo_home}/.agentmux-offline-config"

go_online() {
  if [[ -f "${marker}" ]]; then
    rm -f "${config}" "${marker}"
    echo "cargo-offline: removed ${config}; cargo is online again"
  fi
}

case "${1:-}" in
  probe)
    workspace="${2:?usage: cargo-offline.sh probe <cargo-workspace-dir> <target-triple>}"
    target="${3:?usage: cargo-offline.sh probe <cargo-workspace-dir> <target-triple>}"
    if [[ -e "${config}" ]]; then
      echo "cargo-offline: ${config} already exists; leaving cargo online"
      exit 0
    fi
    started=${SECONDS}
    if err="$(cd "${workspace}" && cargo metadata --locked --offline --format-version 1 \
      --filter-platform "${target}" 2>&1 >/dev/null)"; then
      mkdir -p "${cargo_home}"
      printf '[net]\noffline = true\n' > "${config}"
      : > "${marker}"
      echo "cargo-offline: restored cache covers Cargo.lock ($((SECONDS - started)) s); cargo runs offline"
    else
      echo "::notice title=cargo-offline::restored cache does not cover Cargo.lock; cargo stays online"
      printf '%s\n' "${err}" | tail -n 5
    fi
    ;;
  run)
    shift
    [[ $# -gt 0 ]] || { echo "usage: cargo-offline.sh run <command...>" >&2; exit 2; }
    status=0
    "$@" || status=$?
    if [[ ${status} -ne 0 && -f "${marker}" ]]; then
      echo "::warning title=cargo-offline::command failed while cargo was offline (exit ${status}); retrying online"
      go_online
      status=0
      "$@" || status=$?
    fi
    exit "${status}"
    ;;
  online)
    go_online
    ;;
  *)
    echo "usage: cargo-offline.sh probe <cargo-workspace-dir> <target-triple> | run <command...> | online" >&2
    exit 2
    ;;
esac
