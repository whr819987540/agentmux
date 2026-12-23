# AgentMux Development Workflow Rules

Every code, config, or documentation change in this repository MUST follow the isolated worktree + branch + CI + PR + squash-merge workflow below.

## 1. Never Commit or Push Directly to `main`

- `main` is protected on GitHub: direct pushes are disallowed and every change must arrive via a Pull Request with passing CI.
- Never make development edits in the primary checkout (`main`).

## 2. Standard Change Workflow (Required for Every Modification)

### Step 1: Create a Worktree and Feature Branch

Start from fresh `origin/main` in a dedicated worktree under `.worktrees/` (gitignored):

```bash
./scripts/wt.sh start <type>/<short-slug>
```

Equivalent raw git commands:

```bash
git fetch origin main
git worktree add --no-track -b <type>/<short-slug> .worktrees/<type>-<short-slug> origin/main
```

Branch prefixes: `feat/`, `fix/`, `chore/`, `docs/`, `refactor/`, `test/`.

Perform **all** file edits, local checks, and commits inside `.worktrees/<slug>`.

### Step 2: Run Local Verification Before Pushing

- **Docs-Only Exemption (纯文档修改免跑 CI 与本地测试)**:
  - When a change **only** touches Markdown files (`*.md`, e.g. `README.md`, `AGENTS.md`, `CLAUDE.md`) or `dev-docs/**`, you do **not** need to run local Go / Web / Rust verification, and `.github/workflows/ci.yml` (`Detect Changes`) automatically skips the heavy `Go Test & Vet`, `Web Check, Test & Build`, and `Rust Core (agentmux-core)` jobs so the PR can merge immediately once `Detect Changes` finishes.
  - Because `main` is protected by a GitHub Ruleset, docs-only changes still arrive via worktree + PR + squash-merge (never direct push to `main`).

For any code, config, or workflow change, run the checks matching the areas you touched:

- **Go (`cmd/`, `internal/`)**:
  ```bash
  go vet ./... && go test -race ./...
  ```
- **Web (`web/`)**:
  ```bash
  cd web && npm run check && npm test && npm run build
  ```
  (Note: `npm run build` updates embedded `internal/webui/dist/`.)
- **Rust / Desktop (`desktop/`)**:
  ```bash
  cd desktop && cargo check -p agentmux-core && cargo test -p agentmux-core
  ```

### Step 3: Push Branch, Open PR, and Wait for CI

```bash
# Inside the worktree:
git push -u origin <branch>
gh pr create --base main --fill
gh pr checks --watch
# Or use the helper:
./scripts/wt.sh pr
```

CI workflows that must pass before merging:

- **Required on every PR** (`.github/workflows/ci.yml`):
  - `Go Test & Vet`
  - `Web Check, Test & Build`
  - `Rust Core (agentmux-core)`
- **Triggered when `desktop/**` changes** (`.github/workflows/windows-tauri.yml`, `.github/workflows/linux-tauri.yml`):
  - `Windows Desktop Test`
  - `Linux Desktop Test`

If any check fails, fix it in the same worktree/branch, push again, and wait for all checks to turn green.

### Step 4: Squash-Merge and Clean Up Worktree

Once all CI checks are green:

```bash
# Inside the worktree:
./scripts/wt.sh merge
```

Equivalent manual commands (from primary repo root after leaving the worktree; note: avoid `--delete-branch` inside a worktree because `gh` attempts to check out `main` — GitHub auto-deletes the remote branch on merge):

```bash
gh pr merge <pr-number> --squash
git worktree remove .worktrees/<slug>
git branch -D <branch>
git fetch origin main --prune
```

Only fast-forward local `main` (`git merge --ff-only origin/main`) when the primary checkout working tree is clean.

## 3. Release Builds via Git Tags

- Full release builds are triggered **only when pushing a `v*` tag** (e.g., `v0.1.0`, `v0.2.0-rc.1`) via `.github/workflows/release.yml` (`Release`).
- Tagging builds and publishes a GitHub Release containing:
  - Linux server archives (`agentmux_<version>_linux_amd64.tar.gz`, `agentmux_<version>_linux_arm64.tar.gz`, with freshly built embedded Web UI + `deploy/` configs)
  - Windows Tauri desktop portable executable (`AgentMux_<version>_x64_portable.exe`) + NSIS & MSI installers
  - Linux Tauri desktop packages (`AgentMux_<version>_amd64.deb`, `AgentMux_<version>_amd64.AppImage`)
  - `SHA256SUMS.txt`
- **Mandatory Auto-Release Rule When User Specifies a Version**:
  - **Whenever the user provides a version number in their request (e.g. `v0.1.4` or `0.1.4`)**, you MUST:
    1. Bump the version across all version files (`internal/version/version.go`, `web/package.json`, `web/package-lock.json`, `web/src/lib/components/SettingsModal.svelte`, `desktop/crates/agentmux-core/Cargo.toml`, `desktop/src-tauri/Cargo.toml`, `desktop/src-tauri/tauri.conf.json`, `desktop/src-tauri/ui/settings.html`, `desktop/src-tauri/ui/update.html`, and `desktop/Cargo.lock`).
    2. Complete the standard PR + CI + squash-merge workflow into `main`.
    3. Wait for `origin/main` CI (`ci.yml`) to pass, then create and push the `v<version>` tag immediately to trigger the GitHub `Release` build:
       ```bash
       ./scripts/wt.sh tag v0.1.4
       ```
  - Only skip pushing a release tag when the user did **not** specify a version number and did not request a release.
- **SemVer Guard & `Latest` Enforcement**:
  - `.github/workflows/release.yml` (backed by `scripts/release_version.py`) only runs build/publish jobs when the pushed tag is the **highest SemVer tag** on `origin`; older tags are skipped cleanly.
  - GitHub's `Latest` release pointer is enforced strictly by **highest stable SemVer** (never by publish timestamp).
