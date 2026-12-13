import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

from release_version import parse_semver_tag

WT_SH = SCRIPTS_DIR / "wt.sh"
RELEASE_VERSION_PY = SCRIPTS_DIR / "release_version.py"


FAKE_GH_SCRIPT = """#!/usr/bin/env python3
import json
import os
import sys

log_path = os.environ["FAKE_GH_LOG"]
with open(log_path, "a", encoding="utf-8") as fh:
    fh.write(json.dumps(sys.argv[1:]) + "\\n")

args = sys.argv[1:]
if len(args) >= 3 and args[0] == "pr" and args[1] == "view":
    pr_ref = args[2]
    pr_map = json.loads(os.environ.get("FAKE_GH_PR_MAP", "{}"))
    if pr_ref not in pr_map:
        sys.stderr.write(f"no pull request found for {pr_ref}\\n")
        raise SystemExit(1)
    print(pr_map[pr_ref])
    raise SystemExit(0)

def _flag(name):
    if name in args:
        i = args.index(name)
        if i + 1 < len(args):
            return args[i + 1]
    return ""

created_path = os.environ.get("FAKE_GH_CREATED_STATE", "")

if len(args) >= 2 and args[0] == "pr" and args[1] == "list":
    # Emulates: gh pr list --head <branch> --state open --json number -q '.[0].number // empty'
    head = _flag("--head")
    if _flag("--state") != "open":
        sys.stderr.write("fake gh: expected --state open\\n")
        raise SystemExit(1)
    open_prs = json.loads(os.environ.get("FAKE_GH_OPEN_PRS", "{}"))
    number = open_prs.get(head, "")
    if not number and created_path and os.path.exists(created_path):
        created = json.loads(open(created_path, encoding="utf-8").read())
        number = created.get(head, "")
    if number:
        print(number)
    raise SystemExit(0)

if len(args) >= 2 and args[0] == "pr" and args[1] == "create":
    head = _flag("--head")
    number = os.environ.get("FAKE_GH_CREATE_NUMBER", "")
    if not head or not number or not created_path:
        sys.stderr.write("fake gh: pr create needs --head, FAKE_GH_CREATE_NUMBER and FAKE_GH_CREATED_STATE\\n")
        raise SystemExit(1)
    with open(created_path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({head: number}))
    print(f"https://github.com/owner/repo/pull/{number}")
    raise SystemExit(0)

if len(args) >= 2 and args[0] == "pr" and args[1] == "checks":
    if "--json" in args:
        print("3")
    else:
        print("All checks were successful")
    raise SystemExit(0)

if len(args) >= 2 and args[0] == "pr" and args[1] == "merge":
    print("Squash-merged")
    raise SystemExit(0)

if len(args) >= 2 and args[0] == "run" and args[1] == "list":
    print(os.environ.get("FAKE_GH_CI_CONCLUSION", "success"))
    raise SystemExit(0)

sys.stderr.write(f"unexpected fake gh args: {args}\\n")
raise SystemExit(1)
"""


def run_cmd(args, cwd, env=None, check=True):
    return subprocess.run(
        args,
        cwd=str(cwd),
        env=env,
        text=True,
        capture_output=True,
        check=check,
    )


class WtScriptTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.bare = self.root / "origin.git"
        self.repo = self.root / "repo"
        self.bin_dir = self.root / "bin"
        self.gh_log = self.root / "gh.log"

        self.bare.mkdir()
        self.repo.mkdir()
        self.bin_dir.mkdir()

        run_cmd(["git", "init", "--bare"], cwd=self.bare)
        run_cmd(["git", "symbolic-ref", "HEAD", "refs/heads/main"], cwd=self.bare)

        run_cmd(["git", "init"], cwd=self.repo)
        run_cmd(["git", "checkout", "-B", "main"], cwd=self.repo)
        run_cmd(["git", "config", "user.name", "Test User"], cwd=self.repo)
        run_cmd(["git", "config", "user.email", "test@example.com"], cwd=self.repo)
        run_cmd(["git", "config", "commit.gpgsign", "false"], cwd=self.repo)
        run_cmd(["git", "config", "tag.gpgsign", "false"], cwd=self.repo)

        scripts_dst = self.repo / "scripts"
        scripts_dst.mkdir()
        shutil.copy2(WT_SH, scripts_dst / "wt.sh")
        shutil.copy2(RELEASE_VERSION_PY, scripts_dst / "release_version.py")
        (scripts_dst / "wt.sh").chmod(0o755)
        (self.repo / "README.md").write_text("hello\n", encoding="utf-8")

        run_cmd(["git", "add", "."], cwd=self.repo)
        run_cmd(["git", "commit", "-m", "initial commit"], cwd=self.repo)
        run_cmd(["git", "remote", "add", "origin", str(self.bare)], cwd=self.repo)
        run_cmd(["git", "push", "-u", "origin", "main"], cwd=self.repo)

        fake_gh = self.bin_dir / "gh"
        fake_gh.write_text(FAKE_GH_SCRIPT, encoding="utf-8")
        fake_gh.chmod(fake_gh.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

    def tearDown(self):
        self._tmp.cleanup()

    def _make_env(self, pr_map=None, ci_conclusion="success", open_prs=None, create_number=""):
        env = os.environ.copy()
        env["PATH"] = f"{self.bin_dir}:{env.get('PATH', '')}"
        env["FAKE_GH_LOG"] = str(self.gh_log)
        env["FAKE_GH_PR_MAP"] = json.dumps(pr_map or {})
        env["FAKE_GH_CI_CONCLUSION"] = ci_conclusion
        env["FAKE_GH_OPEN_PRS"] = json.dumps(open_prs or {})
        env["FAKE_GH_CREATE_NUMBER"] = create_number
        env["FAKE_GH_CREATED_STATE"] = str(self.root / "gh_created.json")
        return env

    def _read_gh_calls(self):
        if not self.gh_log.exists():
            return []
        return [
            json.loads(line)
            for line in self.gh_log.read_text(encoding="utf-8").splitlines()
            if line.strip()
        ]

    def _wt_cmd(self, args, cwd, pr_map=None, ci_conclusion="success", open_prs=None, create_number=""):
        return run_cmd(
            ["bash", str(self.repo / "scripts" / "wt.sh"), *args],
            cwd=cwd,
            env=self._make_env(
                pr_map=pr_map,
                ci_conclusion=ci_conclusion,
                open_prs=open_prs,
                create_number=create_number,
            ),
            check=False,
        )

    def test_tag_rejects_invalid_semver_formats(self):
        invalid_tags = [
            "v0.1.2.3",
            "v0.1.2.",
            "v0.1.2-",
            "v0.1.2-rc.",
            "v0.1.2-.rc",
            "v0.1.2-rc..1",
            "v1.2",
            "0.1.2",
            "V0.1.2",
            "v01.2.3",
            "v0.01.2",
            "v0.1.02",
            "v0.1.2+build.1",
            "v0.1.2\nextra",
        ]
        for bad_tag in invalid_tags:
            with self.subTest(tag=bad_tag):
                res = self._wt_cmd(["tag", bad_tag], cwd=self.repo)
                self.assertNotEqual(res.returncode, 0, f"expected failure for {bad_tag!r}")
                self.assertIn("must match", res.stderr)

        # None of the invalid tags should have reached gh or created any git tags.
        self.assertEqual(self._read_gh_calls(), [])
        tags = run_cmd(["git", "tag", "--list"], cwd=self.repo).stdout.strip()
        self.assertEqual(tags, "")

    def test_tag_accepts_valid_strict_three_part_semver_and_prerelease(self):
        valid_tags = [
            "v0.1.0",
            "v0.2.9-rc.1",
            "v0.2.9",
            "v10.20.30-alpha-1.beta.2",
        ]
        for tag in valid_tags:
            with self.subTest(tag=tag):
                self.assertIsNotNone(
                    parse_semver_tag(tag),
                    f"release_version.parse_semver_tag must agree on valid tag {tag!r}",
                )
                res = self._wt_cmd(["tag", tag], cwd=self.repo)
                self.assertEqual(
                    res.returncode,
                    0,
                    f"wt.sh tag {tag!r} failed:\nstdout={res.stdout}\nstderr={res.stderr}",
                )
                remote_tag = run_cmd(
                    ["git", "ls-remote", "--tags", "origin", f"refs/tags/{tag}"],
                    cwd=self.repo,
                ).stdout.strip()
                self.assertTrue(remote_tag, f"expected tag {tag!r} pushed to origin")

    def test_merge_rejects_mismatched_pr_in_feature_worktree_without_deleting(self):
        start_res = self._wt_cmd(["start", "feat/worktree-a"], cwd=self.repo)
        self.assertEqual(start_res.returncode, 0, start_res.stderr)

        wt_a = self.repo / ".worktrees" / "feat-worktree-a"
        self.assertTrue(wt_a.is_dir())
        marker = wt_a / "work_in_progress.txt"
        marker.write_text("important work\n", encoding="utf-8")
        run_cmd(["git", "add", "work_in_progress.txt"], cwd=wt_a)
        run_cmd(["git", "commit", "-m", "wip on worktree-a"], cwd=wt_a)

        res = self._wt_cmd(
            ["merge", "99"],
            cwd=wt_a,
            pr_map={"99": "feat/other-pr"},
        )
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("refusing to merge", res.stderr)
        self.assertIn("feat/other-pr", res.stderr)
        self.assertIn("feat/worktree-a", res.stderr)

        # Must fail before gh pr checks or gh pr merge.
        gh_calls = self._read_gh_calls()
        self.assertEqual(len(gh_calls), 1)
        self.assertEqual(gh_calls[0][:3], ["pr", "view", "99"])

        # Worktree A and branch A must remain completely intact.
        self.assertTrue(wt_a.is_dir())
        self.assertEqual(marker.read_text(encoding="utf-8"), "important work\n")
        branches = run_cmd(
            ["git", "branch", "--list", "feat/worktree-a"], cwd=self.repo
        ).stdout.strip()
        self.assertIn("feat/worktree-a", branches)
        wt_list = run_cmd(["git", "worktree", "list"], cwd=self.repo).stdout
        self.assertIn(str(wt_a.resolve()), wt_list)

    def test_merge_rejects_detached_head_in_worktree(self):
        start_res = self._wt_cmd(["start", "feat/detached-wt"], cwd=self.repo)
        self.assertEqual(start_res.returncode, 0, start_res.stderr)

        wt_dir = self.repo / ".worktrees" / "feat-detached-wt"
        run_cmd(["git", "checkout", "--detach"], cwd=wt_dir)

        res = self._wt_cmd(
            ["merge", "77"],
            cwd=wt_dir,
            pr_map={"77": "feat/detached-wt"},
        )
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("refusing to merge", res.stderr)
        gh_calls = self._read_gh_calls()
        self.assertEqual(len(gh_calls), 1)
        self.assertEqual(gh_calls[0][:2], ["pr", "view"])
        self.assertTrue(wt_dir.is_dir())

    def test_merge_allows_matching_pr_in_feature_worktree_and_cleans_up(self):
        start_res = self._wt_cmd(["start", "feat/worktree-a"], cwd=self.repo)
        self.assertEqual(start_res.returncode, 0, start_res.stderr)

        wt_a = self.repo / ".worktrees" / "feat-worktree-a"
        (wt_a / "feature.txt").write_text("feature\n", encoding="utf-8")
        run_cmd(["git", "add", "feature.txt"], cwd=wt_a)
        run_cmd(["git", "commit", "-m", "add feature"], cwd=wt_a)
        run_cmd(["git", "push", "-u", "origin", "feat/worktree-a"], cwd=wt_a)

        res = self._wt_cmd(
            ["merge", "42"],
            cwd=wt_a,
            pr_map={"42": "feat/worktree-a"},
        )
        self.assertEqual(
            res.returncode,
            0,
            f"expected matching merge to succeed:\nstdout={res.stdout}\nstderr={res.stderr}",
        )

        gh_verbs = [call[:2] for call in self._read_gh_calls()]
        self.assertEqual(gh_verbs, [["pr", "view"], ["pr", "checks"], ["pr", "merge"]])

        # Worktree A, local branch A, and remote branch A should be cleaned up.
        self.assertFalse(wt_a.exists())
        branches = run_cmd(
            ["git", "branch", "--list", "feat/worktree-a"], cwd=self.repo
        ).stdout.strip()
        self.assertEqual(branches, "")
        remote_branch = run_cmd(
            ["git", "ls-remote", "--heads", "origin", "feat/worktree-a"], cwd=self.repo
        ).stdout.strip()
        self.assertEqual(remote_branch, "")

        # Primary checkout and main branch remain intact.
        self.assertTrue(self.repo.is_dir())
        self.assertEqual(
            run_cmd(["git", "rev-parse", "--abbrev-ref", "HEAD"], cwd=self.repo).stdout.strip(),
            "main",
        )

    def test_merge_explicit_pr_from_primary_repo_root_preserves_root_and_main(self):
        # Create an unrelated worktree to confirm primary-root merge does not touch it.
        start_res = self._wt_cmd(["start", "feat/unrelated"], cwd=self.repo)
        self.assertEqual(start_res.returncode, 0, start_res.stderr)
        wt_unrelated = self.repo / ".worktrees" / "feat-unrelated"

        res = self._wt_cmd(
            ["merge", "88"],
            cwd=self.repo,
            pr_map={"88": "feat/other-pr"},
        )
        self.assertEqual(
            res.returncode,
            0,
            f"expected primary-root merge to succeed:\nstdout={res.stdout}\nstderr={res.stderr}",
        )

        gh_verbs = [call[:2] for call in self._read_gh_calls()]
        self.assertEqual(gh_verbs, [["pr", "view"], ["pr", "checks"], ["pr", "merge"]])

        # Primary checkout, main branch, and unrelated worktree remain intact.
        self.assertTrue(self.repo.is_dir())
        self.assertEqual(
            run_cmd(["git", "rev-parse", "--abbrev-ref", "HEAD"], cwd=self.repo).stdout.strip(),
            "main",
        )
        self.assertTrue(wt_unrelated.is_dir())
        branches = run_cmd(
            ["git", "branch", "--list", "feat/unrelated"], cwd=self.repo
        ).stdout.strip()
        self.assertIn("feat/unrelated", branches)

    def _start_pushed_worktree(self, branch):
        res = self._wt_cmd(["start", branch], cwd=self.repo)
        self.assertEqual(res.returncode, 0, res.stderr)
        wt = self.repo / ".worktrees" / branch.replace("/", "-")
        (wt / "feature.txt").write_text("feature\n", encoding="utf-8")
        run_cmd(["git", "add", "feature.txt"], cwd=wt)
        run_cmd(["git", "commit", "-m", "add feature"], cwd=wt)
        run_cmd(["git", "push", "-u", "origin", branch], cwd=wt)
        return wt

    def test_merge_without_pr_arg_uses_open_pr_not_stale_merged_pr(self):
        # R2-L-09: branch name reused; `gh pr view <branch>` would return the
        # old merged PR #12, the open PR is #55.
        wt = self._start_pushed_worktree("feat/reused")
        res = self._wt_cmd(
            ["merge"],
            cwd=wt,
            pr_map={"feat/reused": "feat/reused", "12": "feat/reused", "55": "feat/reused"},
            open_prs={"feat/reused": "55"},
        )
        self.assertEqual(res.returncode, 0, f"stdout={res.stdout}\nstderr={res.stderr}")
        calls = self._read_gh_calls()
        self.assertEqual(calls[0][:2], ["pr", "list"])
        self.assertIn("feat/reused", calls[0])
        self.assertEqual([c[:3] for c in calls[1:]], [["pr", "view", "55"], ["pr", "checks", "55"], ["pr", "merge", "55"]])
        self.assertFalse(any(c[:3] == ["pr", "view", "feat/reused"] for c in calls))
        self.assertFalse(wt.exists())

    def test_merge_without_pr_arg_and_no_open_pr_fails_without_touching_worktree(self):
        wt = self._start_pushed_worktree("feat/reused")
        res = self._wt_cmd(
            ["merge"],
            cwd=wt,
            pr_map={"feat/reused": "feat/reused", "12": "feat/reused"},
            open_prs={},
        )
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("no open PR found", res.stderr)
        verbs = [c[:2] for c in self._read_gh_calls()]
        self.assertEqual(verbs, [["pr", "list"]])
        self.assertTrue(wt.is_dir())

    def test_pr_creates_new_pr_when_only_stale_pr_reuses_branch_name(self):
        wt = self._start_pushed_worktree("feat/reused")
        res = self._wt_cmd(
            ["pr"],
            cwd=wt,
            pr_map={"feat/reused": "feat/reused"},  # what `gh pr view feat/reused` would find
            open_prs={},
            create_number="77",
        )
        self.assertEqual(res.returncode, 0, f"stdout={res.stdout}\nstderr={res.stderr}")
        calls = self._read_gh_calls()
        verbs = [c[:2] for c in calls]
        self.assertEqual(
            verbs,
            [["pr", "list"], ["pr", "create"], ["pr", "list"], ["pr", "checks"], ["pr", "checks"]],
        )
        self.assertIn("feat/reused", calls[1])
        self.assertEqual(calls[3][:3], ["pr", "checks", "77"])
        self.assertEqual(calls[4][:3], ["pr", "checks", "77"])
        self.assertIn("--watch", calls[4])

    def test_pr_reuses_existing_open_pr(self):
        wt = self._start_pushed_worktree("feat/open")
        res = self._wt_cmd(["pr"], cwd=wt, open_prs={"feat/open": "31"})
        self.assertEqual(res.returncode, 0, f"stdout={res.stdout}\nstderr={res.stderr}")
        verbs = [c[:3] for c in self._read_gh_calls()]
        self.assertEqual(verbs[0][:2], ["pr", "list"])
        self.assertNotIn(["pr", "create"], [v[:2] for v in verbs])
        self.assertEqual(verbs[-1], ["pr", "checks", "31"])
        self.assertIn("Existing open PR found: #31", res.stdout)

    def test_merge_without_pr_arg_from_main_fails_safely(self):
        res = self._wt_cmd(["merge"], cwd=self.repo)
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("specify a PR number", res.stderr)
        self.assertEqual(self._read_gh_calls(), [])


if __name__ == "__main__":
    unittest.main()
