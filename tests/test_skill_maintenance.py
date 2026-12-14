import contextlib
import importlib.util
import io
import json
import os
import tempfile
import unittest
from pathlib import Path


SOURCE = Path(__file__).parents[1] / "common/skills-maintenance/check.py"
spec = importlib.util.spec_from_file_location("skill_check", SOURCE)
check = importlib.util.module_from_spec(spec)
assert spec.loader
spec.loader.exec_module(check)


class SkillMaintenanceTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.maintenance = self.root / "common/skills-maintenance"
        self.maintenance.mkdir(parents=True)
        for scope in check.SCOPES:
            if scope == "pi":
                (self.root / scope / "agent" / "skills").mkdir(parents=True)
            else:
                (self.root / scope / "skills").mkdir(parents=True)
        self.old = (check.ROOT, check.MAINTENANCE, check.MANIFEST, check.SKILL_ROOTS)
        check.ROOT = self.root
        check.MAINTENANCE = self.maintenance
        check.MANIFEST = self.maintenance / "manifest.json"
        check.SKILL_ROOTS = {
            "common": self.root / "common" / "skills",
            "pi": self.root / "pi" / "agent" / "skills",
            "antigravity": self.root / "antigravity" / "skills",
        }

    def tearDown(self):
        check.ROOT, check.MAINTENANCE, check.MANIFEST, check.SKILL_ROOTS = self.old
        self.tmp.cleanup()

    def skill(self, scope, name, text=None):
        path = check.SKILL_ROOTS[scope] / name
        path.mkdir()
        (path / "SKILL.md").write_text(text or f"---\nname: {name}\ndescription: test\n---\n", encoding="utf-8")
        return path

    def manifest(self, records):
        check.MANIFEST.write_text(json.dumps({"schema_version": 2, "repositories": {"x": {"cache": "x", "revision": "HEAD"}}, "skills": records}), encoding="utf-8")

    def records(self, scopes):
        result = {s: {} for s in check.SCOPES}
        for scope, names in scopes.items():
            for name in names:
                result[scope][name] = {"tracking": "local"}
        return result

    def upstream_record(self, scope, name, tracking="exact", installed_hash=None):
        record = {
            "tracking": tracking,
            "repository": "x",
            "path": f"skills/{name}",
        }
        if tracking == "overlay":
            overlay_rel = f"overlays/{scope}/{name}.md"
            overlay_path = self.maintenance / overlay_rel
            overlay_path.parent.mkdir(parents=True, exist_ok=True)
            overlay_path.write_text("# Overlay\n", encoding="utf-8")
            record["overlay"] = overlay_rel
        record["installed_hash"] = (
            installed_hash
            if installed_hash is not None
            else check.directory_hash(check.SKILL_ROOTS[scope] / name)
        )
        return record

    def test_clean_scopes_and_common_alias(self):
        self.skill("common", "shared")
        self.skill("pi", "own")
        (check.SKILL_ROOTS["pi"] / "shared").symlink_to(Path("../../../common/skills/shared"))
        self.manifest(self.records({"common": ["shared"], "pi": ["own"]}))
        self.assertEqual(check.main([]), 0)

    def test_broken_link_and_unknown_directory_fail(self):
        path = self.skill("common", "shared", "---\nname: shared\ndescription: test\n---\n[bad](missing.md)\n")
        (check.SKILL_ROOTS["common"] / "unknown").mkdir()
        (check.SKILL_ROOTS["common"] / "unknown" / "SKILL.md").write_text("", encoding="utf-8")
        self.manifest(self.records({"common": ["shared"]}))
        self.assertNotEqual(check.main([]), 0)

    def test_local_skill_edit_does_not_cause_drift(self):
        path = self.skill("common", "shared")
        self.manifest(self.records({"common": ["shared"]}))
        self.assertEqual(check.main([]), 0)
        (path / "SKILL.md").write_text("---\nname: shared\ndescription: updated\n---\nchanged body\n", encoding="utf-8")
        (path / "extra.md").write_text("notes\n", encoding="utf-8")
        self.assertEqual(check.main([]), 0)

    def test_local_skill_rejects_installed_hash(self):
        path = self.skill("common", "shared")
        records = self.records({"common": ["shared"]})
        records["common"]["shared"]["installed_hash"] = check.directory_hash(path)
        self.manifest(records)
        before = check.MANIFEST.read_text()
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            self.assertNotEqual(check.main([]), 0)
        self.assertIn("local skill must not declare installed_hash", stderr.getvalue())
        self.assertNotEqual(check.main(["--refresh-installed-hashes"]), 0)
        self.assertEqual(check.MANIFEST.read_text(), before)

    def test_exact_and_overlay_skill_edits_cause_drift(self):
        exact_path = self.skill("common", "exact-skill")
        overlay_path = self.skill("common", "overlay-skill")
        records = self.records({})
        records["common"]["exact-skill"] = self.upstream_record("common", "exact-skill", tracking="exact")
        records["common"]["overlay-skill"] = self.upstream_record("common", "overlay-skill", tracking="overlay")
        self.manifest(records)
        self.assertEqual(check.main([]), 0)
        (exact_path / "SKILL.md").write_text("---\nname: exact-skill\ndescription: edited\n---\n", encoding="utf-8")
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            self.assertNotEqual(check.main(["--skill", "common/exact-skill"]), 0)
        self.assertIn("installed hash drift", stderr.getvalue())
        (overlay_path / "SKILL.md").write_text("---\nname: overlay-skill\ndescription: edited\n---\n", encoding="utf-8")
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            self.assertNotEqual(check.main(["--skill", "common/overlay-skill"]), 0)
        self.assertIn("installed hash drift", stderr.getvalue())

    def test_refresh_updates_upstream_without_adding_hash_to_local(self):
        self.skill("common", "local-skill")
        self.skill("common", "exact-skill")
        self.skill("common", "overlay-skill")
        records = self.records({"common": ["local-skill"]})
        records["common"]["exact-skill"] = self.upstream_record("common", "exact-skill", tracking="exact", installed_hash="old-exact")
        records["common"]["overlay-skill"] = self.upstream_record("common", "overlay-skill", tracking="overlay", installed_hash="old-overlay")
        self.manifest(records)
        self.assertEqual(check.main(["--refresh-installed-hashes"]), 0)
        refreshed = json.loads(check.MANIFEST.read_text())
        self.assertNotIn("installed_hash", refreshed["skills"]["common"]["local-skill"])
        self.assertEqual(
            refreshed["skills"]["common"]["exact-skill"]["installed_hash"],
            check.directory_hash(check.SKILL_ROOTS["common"] / "exact-skill"),
        )
        self.assertEqual(
            refreshed["skills"]["common"]["overlay-skill"]["installed_hash"],
            check.directory_hash(check.SKILL_ROOTS["common"] / "overlay-skill"),
        )
        self.assertEqual(check.main(["--refresh-installed-hashes", "--skill", "common/local-skill"]), 0)
        refreshed = json.loads(check.MANIFEST.read_text())
        self.assertNotIn("installed_hash", refreshed["skills"]["common"]["local-skill"])

    def test_refresh_does_not_write_on_structural_error(self):
        self.skill("common", "shared")
        self.manifest(self.records({}))
        before = check.MANIFEST.read_text()
        self.assertNotEqual(check.main(["--refresh-installed-hashes"]), 0)
        self.assertEqual(check.MANIFEST.read_text(), before)

    def test_hash_drift_is_refreshable_in_selected_scope(self):
        self.skill("common", "shared")
        records = self.records({})
        records["common"]["shared"] = self.upstream_record("common", "shared", installed_hash="old")
        self.manifest(records)
        self.assertEqual(check.main(["--scope", "common", "--refresh-installed-hashes"]), 0)
        refreshed = json.loads(check.MANIFEST.read_text())
        self.assertEqual(refreshed["skills"]["common"]["shared"]["installed_hash"], check.directory_hash(check.SKILL_ROOTS["common"] / "shared"))

    def test_refresh_single_skill_leaves_other_drifted_skill_in_same_scope_untouched(self):
        self.skill("common", "alpha")
        self.skill("common", "beta")
        records = self.records({})
        records["common"]["alpha"] = self.upstream_record("common", "alpha", installed_hash="old-alpha")
        records["common"]["beta"] = self.upstream_record("common", "beta", installed_hash="old-beta")
        self.manifest(records)
        self.assertEqual(check.main(["--refresh-installed-hashes", "--skill", "common/alpha"]), 0)
        refreshed = json.loads(check.MANIFEST.read_text())
        self.assertEqual(
            refreshed["skills"]["common"]["alpha"]["installed_hash"],
            check.directory_hash(check.SKILL_ROOTS["common"] / "alpha"),
        )
        self.assertEqual(refreshed["skills"]["common"]["beta"]["installed_hash"], "old-beta")

    def test_refresh_rejects_unknown_or_invalid_skill_selector(self):
        self.skill("common", "alpha")
        records = self.records({})
        records["common"]["alpha"] = self.upstream_record("common", "alpha", installed_hash="old-alpha")
        self.manifest(records)
        before = check.MANIFEST.read_text()
        self.assertNotEqual(check.main(["--refresh-installed-hashes", "--skill", "common/missing"]), 0)
        self.assertNotEqual(check.main(["--refresh-installed-hashes", "--skill", "alpha"]), 0)
        self.assertNotEqual(
            check.main(["--scope", "pi", "--refresh-installed-hashes", "--skill", "common/alpha"]), 0
        )
        self.assertEqual(check.MANIFEST.read_text(), before)

    def test_hash_algorithm_keeps_symlink_kind(self):
        path = self.skill("common", "shared")
        (path / "file").write_text("x")
        (path / "alias").symlink_to("file")
        self.assertNotEqual(check.directory_hash(path), check.directory_hash(path / "file"))

    def test_hash_tracks_executable_bit_but_not_group_write_permission(self):
        path = self.skill("common", "shared")
        skill_file = path / "SKILL.md"
        skill_file.chmod(0o644)
        regular = check.directory_hash(path)
        skill_file.chmod(0o664)
        self.assertEqual(check.directory_hash(path), regular)
        skill_file.chmod(0o755)
        executable = check.directory_hash(path)
        self.assertNotEqual(executable, regular)
        skill_file.chmod(0o775)
        self.assertEqual(check.directory_hash(path), executable)


if __name__ == "__main__":
    unittest.main()
