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

Run the checks matching the areas you touched:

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
- **Triggered when `desktop/**` changes** (`.github/workflows/windows-tauri.yml`):
  - `Windows Desktop Test`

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
  - `SHA256SUMS.txt`
- Create and push a release tag (only when explicitly requested by the user):
  ```bash
  ./scripts/wt.sh tag v0.1.0
  ```
  (Verifies `origin/main` CI is green, creates an annotated tag on `origin/main`, and pushes the tag to trigger `Release`.)
