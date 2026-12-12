import unittest

from release_version import (
    evaluate_tag,
    extract_tags_from_lines,
    flatten_releases,
    parse_semver_tag,
    resolve_highest_stable_release,
)


class ReleaseVersionTest(unittest.TestCase):
    def test_semver_ordering(self):
        self.assertLess(parse_semver_tag("v0.1.2"), parse_semver_tag("v0.1.3"))
        self.assertLess(parse_semver_tag("v0.1.2"), parse_semver_tag("v0.1.10"))
        self.assertLess(parse_semver_tag("v0.1.3-rc.1"), parse_semver_tag("v0.1.3"))
        self.assertLess(parse_semver_tag("v0.1.3-rc.2"), parse_semver_tag("v0.1.3-rc.10"))
        self.assertLess(parse_semver_tag("v0.1.3-alpha.1"), parse_semver_tag("v0.1.3-beta.1"))
        self.assertEqual(parse_semver_tag("v0.1.3+meta1"), parse_semver_tag("v0.1.3+meta2"))
        self.assertEqual(parse_semver_tag("v0.2").msi_version, "0.2.0")
        self.assertIsNone(parse_semver_tag("0.1.3"))
        self.assertIsNone(parse_semver_tag("vfoo"))

    def test_older_tag_skips_build_when_newer_tag_exists(self):
        # Core scenario: v0.1.3 already exists, pushing v0.1.2 must NOT trigger build or Latest
        res = evaluate_tag("v0.1.2", ["v0.1.0", "v0.1.1", "v0.1.2", "v0.1.3"])
        self.assertFalse(res["should_build"])
        self.assertFalse(res["make_latest"])
        self.assertEqual(res["highest_tag"], "v0.1.3")
        self.assertEqual(res["highest_stable_tag"], "v0.1.3")

    def test_newest_stable_tag_triggers_build_and_becomes_latest(self):
        res = evaluate_tag("v0.1.3", ["v0.1.0", "v0.1.1", "v0.1.2", "v0.1.3"])
        self.assertTrue(res["should_build"])
        self.assertTrue(res["make_latest"])
        self.assertFalse(res["is_prerelease"])
        self.assertEqual(res["version"], "0.1.3")
        self.assertEqual(res["tauri_version"], "0.1.3")
        self.assertEqual(res["msi_version"], "0.1.3")

    def test_prerelease_newer_than_stable_builds_without_taking_latest(self):
        res = evaluate_tag("v0.1.4-rc.1", ["v0.1.1", "v0.1.3", "v0.1.4-rc.1"])
        self.assertTrue(res["should_build"])
        self.assertTrue(res["is_prerelease"])
        self.assertFalse(res["make_latest"])
        self.assertEqual(res["highest_tag"], "v0.1.4-rc.1")
        self.assertEqual(res["highest_stable_tag"], "v0.1.3")
        self.assertEqual(res["msi_version"], "0.1.4")

    def test_prerelease_older_than_stable_skips_build(self):
        res = evaluate_tag("v0.1.3-rc.1", ["v0.1.1", "v0.1.3", "v0.1.3-rc.1"])
        self.assertFalse(res["should_build"])
        self.assertFalse(res["make_latest"])

    def test_extract_tags_from_ls_remote_output(self):
        lines = [
            "aaa111\trefs/tags/v0.1.0",
            "bbb222\trefs/tags/v0.1.0^{}",
            "ccc333\trefs/tags/v0.1.3",
            "ddd444\trefs/tags/non-semver",
        ]
        self.assertEqual(
            extract_tags_from_lines(lines),
            ["v0.1.0", "v0.1.3", "non-semver"],
        )

    def test_resolve_highest_stable_release_ignores_publish_time_order(self):
        # Even if v0.1.2 was published later (higher id / later timestamp), v0.1.3 must win!
        slurped = [
            [
                {"id": 100, "tag_name": "v0.1.3", "draft": False, "prerelease": False},
                {"id": 200, "tag_name": "v0.1.2", "draft": False, "prerelease": False},
                {"id": 300, "tag_name": "v0.1.4-rc.1", "draft": False, "prerelease": True},
                {"id": 400, "tag_name": "v0.2.0", "draft": True, "prerelease": False},
            ]
        ]
        releases = flatten_releases(slurped)
        best = resolve_highest_stable_release(releases)
        self.assertIsNotNone(best)
        self.assertEqual(best["id"], 100)
        self.assertEqual(best["tag_name"], "v0.1.3")

    def test_make_latest_respects_existing_higher_published_release(self):
        # Even if tag list missed v0.1.4, existing published stable release v0.1.4 blocks v0.1.3 from taking Latest
        res = evaluate_tag(
            "v0.1.3",
            ["v0.1.1", "v0.1.3"],
            published_releases=[
                {"id": 500, "tag_name": "v0.1.4", "draft": False, "prerelease": False}
            ],
        )
        self.assertTrue(res["should_build"])
        self.assertFalse(res["make_latest"])


if __name__ == "__main__":
    unittest.main()
