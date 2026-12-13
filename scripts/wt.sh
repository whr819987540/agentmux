#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./scripts/wt.sh <command> [args...]

Commands:
  start <branch> [base]          Fetch origin/main and create worktree .worktrees/<slug> on <branch> (default base: origin/main)
  pr [gh pr create args...]      Push current worktree branch, create/open PR against main, and watch CI checks
  merge [pr-number]              Wait for CI checks, squash-merge PR (delete remote branch), and clean up worktree
  cleanup <branch-or-path>       Remove a worktree under .worktrees/ and delete its local branch
  tag <vX.Y.Z> [--force]         Create annotated tag on origin/main and push it to trigger Release Build
  list                           List active git worktrees
EOF
}

resolve_repo_root() {
  local common_dir
  common_dir="$(cd "$(git rev-parse --git-common-dir)" && pwd -P)"
  dirname "${common_dir}"
}

sanitize_slug() {
  local raw="$1"
  local slug="${raw//\//-}"
  slug="$(printf '%s' "${slug}" | sed -E 's/[^A-Za-z0-9._-]+/-/g; s/^-+//; s/-+$//')"
  printf '%s' "${slug}"
}

cmd_start() {
  if [ $# -lt 1 ]; then
    echo "error: branch name required (e.g. feat/my-change)" >&2
    exit 1
  fi
  local branch="$1"
  local base="${2:-origin/main}"

  if [ "${branch}" = "main" ] || [ "${branch}" = "master" ]; then
    echo "error: refusing to create worktree on protected branch '${branch}'" >&2
    exit 1
  fi

  local repo_root slug wt_path
  repo_root="$(resolve_repo_root)"
  slug="$(sanitize_slug "${branch}")"
  if [ -z "${slug}" ]; then
    echo "error: invalid branch name '${branch}'" >&2
    exit 1
  fi
  wt_path="${repo_root}/.worktrees/${slug}"

  if [ -e "${wt_path}" ]; then
    echo "error: worktree path already exists: ${wt_path}" >&2
    exit 1
  fi

  mkdir -p "${repo_root}/.worktrees"
  git -C "${repo_root}" fetch origin main
  git -C "${repo_root}" worktree add --no-track -b "${branch}" "${wt_path}" "${base}"
  echo "Created worktree: ${wt_path} (branch: ${branch})"
}

# Print the number of the OPEN pull request whose head is <branch>, or nothing.
# `gh pr view <branch>` is not used on purpose: when no open PR exists it falls
# back to an older merged/closed PR that reused the branch name.
open_pr_for_branch() {
  local branch="$1"
  gh pr list --head "${branch}" --state open --json number -q '.[0].number // empty'
}

cmd_pr() {
  local branch
  branch="$(git rev-parse --abbrev-ref HEAD)"
  if [ "${branch}" = "main" ] || [ "${branch}" = "master" ] || [ "${branch}" = "HEAD" ]; then
    echo "error: run 'pr' from a feature branch inside a worktree (current: ${branch})" >&2
    exit 1
  fi

  if [ -n "$(git status --porcelain)" ]; then
    echo "error: working tree has uncommitted changes; commit or stash them first" >&2
    exit 1
  fi

  git push -u origin "${branch}"

  local pr_number
  pr_number="$(open_pr_for_branch "${branch}")"
  if [ -n "${pr_number}" ]; then
    echo "Existing open PR found: #${pr_number}"
  else
    gh pr create --base main --head "${branch}" --fill "$@"
    pr_number="$(open_pr_for_branch "${branch}")"
    if [ -z "${pr_number}" ]; then
      echo "error: could not find the open PR for branch '${branch}' after creating it" >&2
      exit 1
    fi
  fi

  echo "Waiting for CI checks to register on PR #${pr_number}..."
  local attempt=0
  local count=0
  while [ "${attempt}" -lt 15 ]; do
    count="$(gh pr checks "${pr_number}" --json name -q 'length' 2>/dev/null || echo 0)"
    if [ "${count}" -gt 0 ] 2>/dev/null; then
      break
    fi
    attempt=$((attempt + 1))
    sleep 2
  done

  echo "Watching PR #${pr_number} checks..."
  gh pr checks "${pr_number}" --watch
}

cmd_merge() {
  local pr_ref="${1:-}"
  local repo_root cur_top branch pr_branch
  repo_root="$(resolve_repo_root)"
  cur_top="$(cd "$(git rev-parse --show-toplevel)" && pwd -P)"
  branch="$(git rev-parse --abbrev-ref HEAD)"

  if [ -z "${pr_ref}" ]; then
    if [ "${branch}" = "main" ] || [ "${branch}" = "master" ] || [ "${branch}" = "HEAD" ]; then
      echo "error: specify a PR number or run 'merge' from a feature branch worktree" >&2
      exit 1
    fi
    pr_ref="$(open_pr_for_branch "${branch}")"
    if [ -z "${pr_ref}" ]; then
      echo "error: no open PR found for branch '${branch}' (merged/closed PRs that reused the name are ignored); run './scripts/wt.sh pr' first or pass a PR number" >&2
      exit 1
    fi
  fi

  pr_branch="$(gh pr view "${pr_ref}" --json headRefName -q .headRefName)"

  if [ "${cur_top}" != "${repo_root}" ]; then
    if [ "${branch}" = "HEAD" ] || [ -z "${pr_branch}" ] || [ "${branch}" != "${pr_branch}" ]; then
      echo "error: refusing to merge PR '${pr_ref}' (head branch '${pr_branch:-unknown}') from worktree '${cur_top}' on branch '${branch}'; switch to the matching worktree or run from primary repo root (${repo_root})" >&2
      exit 1
    fi
  fi

  echo "Verifying PR checks before merge..."
  gh pr checks "${pr_ref}" --watch

  echo "Squash-merging PR ${pr_ref}..."
  gh pr merge "${pr_ref}" --squash

  # GitHub repo setting delete_branch_on_merge removes the remote branch automatically;
  # ensure cleanup if it still exists without triggering gh's local checkout of main.
  if [ -n "${pr_branch}" ] && [ "${pr_branch}" != "main" ] && [ "${pr_branch}" != "master" ] && git -C "${repo_root}" ls-remote --heads origin "${pr_branch}" | grep -q .; then
    git -C "${repo_root}" push origin --delete "${pr_branch}" >/dev/null 2>&1 || true
  fi

  git -C "${repo_root}" fetch origin main --prune

  if [ "${cur_top}" != "${repo_root}" ]; then
    echo "Cleaning up worktree ${cur_top}..."
    cd "${repo_root}"
    git -C "${repo_root}" worktree remove "${cur_top}"
    if [ "${branch}" != "main" ] && [ "${branch}" != "master" ] && [ "${branch}" != "HEAD" ]; then
      git -C "${repo_root}" branch -D "${branch}" >/dev/null 2>&1 || true
    fi
    git -C "${repo_root}" worktree prune
  fi

  local main_branch
  main_branch="$(git -C "${repo_root}" rev-parse --abbrev-ref HEAD)"
  if [ "${main_branch}" = "main" ] && [ -z "$(git -C "${repo_root}" status --porcelain)" ]; then
    git -C "${repo_root}" merge --ff-only origin/main
  else
    echo "Note: primary repo (${repo_root}) has uncommitted changes or is not on main; skipped local main fast-forward."
  fi
}

cmd_cleanup() {
  if [ $# -lt 1 ]; then
    echo "error: branch name or worktree path required" >&2
    exit 1
  fi
  local target="$1"
  local repo_root wt_path branch=""
  repo_root="$(resolve_repo_root)"

  if [ -d "${target}" ]; then
    wt_path="$(cd "${target}" && pwd)"
  elif [ -d "${repo_root}/.worktrees/${target}" ]; then
    wt_path="${repo_root}/.worktrees/${target}"
  else
    local slug
    slug="$(sanitize_slug "${target}")"
    if [ -d "${repo_root}/.worktrees/${slug}" ]; then
      wt_path="${repo_root}/.worktrees/${slug}"
      branch="${target}"
    else
      echo "error: worktree not found for '${target}'" >&2
      exit 1
    fi
  fi

  if [ "${wt_path}" = "${repo_root}" ]; then
    echo "error: refusing to remove primary repository root" >&2
    exit 1
  fi

  if [ -z "${branch}" ]; then
    branch="$(git -C "${wt_path}" rev-parse --abbrev-ref HEAD 2>/dev/null || true)"
  fi

  cd "${repo_root}"
  git -C "${repo_root}" worktree remove "${wt_path}"
  if [ -n "${branch}" ] && [ "${branch}" != "main" ] && [ "${branch}" != "master" ] && [ "${branch}" != "HEAD" ]; then
    git -C "${repo_root}" branch -D "${branch}" >/dev/null 2>&1 || true
  fi
  git -C "${repo_root}" worktree prune
  echo "Cleaned up worktree: ${wt_path}"
}

cmd_tag() {
  if [ $# -lt 1 ]; then
    echo "error: semver tag required (e.g. v0.1.0)" >&2
    exit 1
  fi
  local tag="$1"
  local force="${2:-}"
  local semver_re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'

  if [[ ! "${tag}" =~ ${semver_re} ]]; then
    echo "error: tag '${tag}' must match vX.Y.Z (optional prerelease suffix, e.g. v0.1.0-rc.1)" >&2
    exit 1
  fi

  local repo_root sha
  repo_root="$(resolve_repo_root)"
  git -C "${repo_root}" fetch origin main --tags

  if git -C "${repo_root}" rev-parse "refs/tags/${tag}" >/dev/null 2>&1; then
    echo "error: tag '${tag}' already exists locally" >&2
    exit 1
  fi
  if git -C "${repo_root}" ls-remote --tags origin "refs/tags/${tag}" | grep -q .; then
    echo "error: tag '${tag}' already exists on origin" >&2
    exit 1
  fi

  if [ "${force}" != "--force" ] && [ -f "${repo_root}/scripts/release_version.py" ] && command -v python3 >/dev/null 2>&1; then
    if ! git -C "${repo_root}" ls-remote --tags --refs origin 'refs/tags/v*' \
      | python3 "${repo_root}/scripts/release_version.py" check-tag --tag "${tag}" --tags-stdin --fail-if-older >/dev/null; then
      echo "error: tag '${tag}' is older than the highest existing SemVer tag on origin." >&2
      echo "Only the newest SemVer tag triggers a release build (pass '--force' to override)." >&2
      exit 1
    fi
  fi

  sha="$(git -C "${repo_root}" rev-parse origin/main)"
  if [ "${force}" != "--force" ]; then
    local ci_conclusion
    ci_conclusion="$(gh run list --branch main --workflow ci.yml --commit "${sha}" --limit 1 --json conclusion -q '.[0].conclusion // ""')"
    if [ "${ci_conclusion}" != "success" ]; then
      echo "error: latest CI run on origin/main (${sha:0:7}) has conclusion '${ci_conclusion:-none}', expected 'success'." >&2
      echo "Wait for CI on main to pass, or re-run with '--force'." >&2
      exit 1
    fi
  fi

  git -C "${repo_root}" tag -a "${tag}" "${sha}" -m "Release ${tag}"
  git -C "${repo_root}" push origin "${tag}"
  echo "Pushed tag ${tag} at ${sha:0:7}; Release Build workflow triggered."
}

cmd_list() {
  local repo_root
  repo_root="$(resolve_repo_root)"
  git -C "${repo_root}" worktree list
}

main() {
  local cmd="${1:-}"
  if [ -z "${cmd}" ] || [ "${cmd}" = "-h" ] || [ "${cmd}" = "--help" ]; then
    usage
    exit 0
  fi
  shift
  case "${cmd}" in
    start) cmd_start "$@" ;;
    pr) cmd_pr "$@" ;;
    merge) cmd_merge "$@" ;;
    cleanup) cmd_cleanup "$@" ;;
    tag) cmd_tag "$@" ;;
    list) cmd_list "$@" ;;
    *)
      echo "error: unknown command '${cmd}'" >&2
      usage >&2
      exit 1
      ;;
  esac
}

main "$@"
