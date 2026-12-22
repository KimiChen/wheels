"""Offline tests of build input validation, atomic preparation, and release contents."""
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from contextlib import redirect_stderr
from unittest import mock

SPEC = importlib.util.spec_from_file_location("frp_pipeline", Path(__file__).resolve().parents[1] / "scripts" / "frp.py")
frp = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(frp)


class PipelineTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.base = Path(self.temporary.name)
        self.root = self.base / "project"
        self.root.mkdir()
        self.upstream = self.base / "mirror"
        self.upstream.mkdir()
        self.git_env = {**frp.clean_environment(), "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
                        "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid"}
        self.git("init", "--initial-branch=main")
        (self.upstream / "go.mod").write_text("module github.com/fatedier/frp\n\ngo 1.25.0\n")
        (self.upstream / "fixture.txt").write_text("original\n")
        self.git("add", ".")
        self.git("commit", "-m", "Local upstream fixture")
        self.git("tag", "-a", "v1.2.3", "-m", "Annotated fixture release")
        self.commit = self.git("rev-parse", "HEAD")
        self.tag = self.git("rev-parse", "refs/tags/v1.2.3")
        self.lock = {"schema_version": 1, "repository": frp.OFFICIAL_REPOSITORY, "tag": "v1.2.3",
                     "tag_object": self.tag, "commit": self.commit, "license": "Apache-2.0"}
        self.write_lock()
        (self.root / "patches").mkdir()
        (self.root / "patches" / "series").write_text("# Empty baseline\n")
        for name in frp.OVERLAYS:
            (self.root / name).mkdir()
            (self.root / name / "README.md").write_text(name + "\n")
        for name in ("LICENSE", "THIRD_PARTY_NOTICES.md"):
            (self.root / name).write_text(name + "\n")
        self.env = {"FRP_MONITOR_UPSTREAM_MIRROR": str(self.upstream)}

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.upstream, env=self.git_env, check=True,
                              capture_output=True, text=True).stdout.strip()

    def write_lock(self):
        text = "".join(f"{name} = {json.dumps(value)}\n" for name, value in self.lock.items())
        (self.root / "upstream.lock").write_text(text)

    def pipeline(self):
        return frp.Pipeline(self.root, self.env)

    def test_repeat_prepare_replaces_edits_and_refreshes_only_explicit_overlays(self):
        (self.root / "unrelated-secret.txt").write_text("do-not-copy")
        pipeline = self.pipeline()
        first = pipeline.prepare()
        (pipeline.source / "fixture.txt").write_text("modified cache\n")
        (self.root / "shared" / "README.md").write_text("updated shared\n")
        second = pipeline.prepare()
        self.assertEqual((pipeline.source / "fixture.txt").read_text(), "original\n")
        self.assertEqual((pipeline.source / "extension/frpmonitor/shared/README.md").read_text(), "updated shared\n")
        self.assertNotEqual(first["overlays"], second["overlays"])
        self.assertFalse((pipeline.source / "unrelated-secret.txt").exists())
        self.assertFalse((pipeline.source / ".git").exists())
        self.assertEqual(set(path.name for path in (pipeline.source / "extension/frpmonitor").iterdir()), set(frp.OVERLAYS))

    def test_lock_rejects_unknown_or_missing_fields_and_other_schemas(self):
        for field, value in (("schema_version", 2), ("surprise", "command"), ("license", None)):
            with self.subTest(field=field):
                original = dict(self.lock)
                if value is None:
                    del self.lock[field]
                else:
                    self.lock[field] = value
                self.write_lock()
                with self.assertRaises(frp.PipelineError):
                    self.pipeline()
                self.lock = original
        self.assertFalse((self.root / ".cache").exists())

    def test_lock_ids_that_are_not_full_object_ids_never_prepare(self):
        self.lock["commit"] = "HEAD"
        self.write_lock()
        pipeline = self.pipeline()
        with self.assertRaises(frp.PipelineError):
            pipeline.prepare()
        self.assertFalse(pipeline.source.exists())

    def test_tag_object_and_resolved_commit_must_both_match(self):
        for field in ("tag_object", "commit"):
            with self.subTest(field=field):
                original = self.lock[field]
                self.lock[field] = "0" * 40
                self.write_lock()
                pipeline = self.pipeline()
                with self.assertRaises(frp.PipelineError):
                    pipeline.prepare()
                self.assertFalse(pipeline.source.exists())
                self.lock[field] = original

    def test_literal_dotenv_allowlist_and_environment_precedence(self):
        (self.root / ".env").write_text("IGNORED=$(touch should-not-exist)\n"
                                       "FRP_MONITOR_CACHE_DIR='.cache/nested cache'\n"
                                       "FRP_MONITOR_OUTPUT_DIR=dist/from-file # comment\n")
        values = frp.read_config(self.root, {"FRP_MONITOR_OUTPUT_DIR": "dist/from-environment"})
        self.assertEqual(values, {"FRP_MONITOR_CACHE_DIR": ".cache/nested cache", "FRP_MONITOR_OUTPUT_DIR": "dist/from-environment"})
        self.assertFalse((self.root / "should-not-exist").exists())
        (self.root / ".env").write_text("FRP_MONITOR_CACHE_DIR=$(touch should-not-exist)\n")
        with self.assertRaises(frp.PipelineError):
            frp.read_config(self.root, {})

    def test_cli_reports_failures_without_a_traceback(self):
        errors = io.StringIO()
        with mock.patch.object(frp, 'Pipeline') as constructor, redirect_stderr(errors):
            constructor.return_value.prepare.side_effect = frp.PipelineError('Cannot extract the source archive')
            self.assertEqual(frp.main(['prepare']), 1)
        self.assertIn('frp-plus: Cannot extract the source archive', errors.getvalue())
        self.assertNotIn('Traceback', errors.getvalue())

    def test_empty_optional_mirror_uses_official_repository(self):
        (self.root / ".env").write_text("FRP_MONITOR_UPSTREAM_MIRROR=\n")
        self.assertEqual(frp.Pipeline(self.root, {}).origin, frp.OFFICIAL_REPOSITORY)
        self.assertEqual(frp.Pipeline(self.root, {"FRP_MONITOR_UPSTREAM_MIRROR": ""}).origin, frp.OFFICIAL_REPOSITORY)

    def test_generated_paths_stay_inside_the_ignored_areas(self):
        for value in (".", "../outside", ".cache/../../outside", ".cache/../dist", str(self.base / "outside")):
            with self.subTest(value=value), self.assertRaises(frp.PipelineError):
                frp.Pipeline(self.root, {**self.env, "FRP_MONITOR_CACHE_DIR": value})
        self.assertEqual(frp.Pipeline(self.root, {**self.env, "FRP_MONITOR_CACHE_DIR": ".cache/a/../b"}).cache, self.root.resolve() / ".cache/b")

    def test_patch_applies_then_failure_publishes_no_dirty_or_stale_tree(self):
        patch = self.root / "patches" / "0001-fixture.patch"
        patch.write_text("diff --git a/fixture.txt b/fixture.txt\n--- a/fixture.txt\n+++ b/fixture.txt\n@@ -1 +1 @@\n-original\n+patched\n")
        (self.root / "patches" / "series").write_text(patch.name + "\n")
        pipeline = self.pipeline()
        pipeline.prepare()
        self.assertEqual((pipeline.source / "fixture.txt").read_text(), "patched\n")
        patch.write_text(patch.read_text().replace("-original", "-not-present"))
        with self.assertRaises(frp.PipelineError):
            pipeline.prepare()
        self.assertFalse(pipeline.source.exists())
        self.assertFalse(list(pipeline.source.parent.glob(".prepare-*")))

    def test_git_replace_refs_cannot_change_pinned_archive(self):
        pipeline = self.pipeline()
        pipeline.prepare()
        (self.upstream / "fixture.txt").write_text("replacement\n")
        self.git("add", "fixture.txt")
        self.git("commit", "-m", "Replacement fixture")
        replacement = self.git("rev-parse", "HEAD")
        pipeline.git("fetch", str(self.upstream), "HEAD")
        pipeline.git("replace", self.commit, replacement)
        pipeline.prepare()
        self.assertEqual((pipeline.source / "fixture.txt").read_text(), "original\n")

    def test_web_cache_validates_both_complete_asset_trees(self):
        pipeline = self.pipeline()
        pipeline.prepare()
        web = pipeline.source / "web"
        web.mkdir()
        (web / "package-lock.json").write_text("{}\n")
        builds = []

        def fake_run(command, **kwargs):
            if command == ["node", "--version"]:
                return "v26.5.0"
            if command == ["npm", "--version"]:
                return "11.17.0"
            if command[:3] == ["npm", "run", "build"]:
                workspace = command[-1]
                builds.append(workspace)
                destination = web / workspace / "dist"
                destination.mkdir(parents=True, exist_ok=True)
                (destination / "index.html").write_text("<html>fixture</html>")
                (destination / "app.js").write_text("console.log('fixture')")
            return ""

        with mock.patch.object(frp, "run", side_effect=fake_run):
            first = pipeline.web_assets()
            self.assertEqual(builds, ["frpc", "frps"])
            second = pipeline.web_assets()
            self.assertEqual(first, second)
            self.assertEqual(builds, ["frpc", "frps"])
            cached = pipeline.cache / "web-assets" / first["input_sha256"]
            (cached / "frps" / "app.js").write_text("corrupted")
            pipeline.web_assets()
            self.assertEqual(builds, ["frpc", "frps", "frpc", "frps"])
            (cached / "frpc" / "unexpected.js").write_text("extra file")
            pipeline.web_assets()
            self.assertEqual(len(builds), 6)

    def test_go_environment_drops_ambient_module_fetch_settings(self):
        ambient = {"GOPATH": "/tmp/ambient-gopath", "GOPROXY": "https://proxy.invalid", "GOSUMDB": "off",
                   "GONOPROXY": "*.internal", "GONOSUMDB": "*.internal", "GOPRIVATE": "*.internal", "GOVCS": "off"}
        with mock.patch.dict(os.environ, ambient):
            env = self.pipeline().go_environment()
        for name in ambient:
            self.assertNotIn(name, env)
        self.assertEqual(env["GOWORK"], "off")
        self.assertEqual(env["GOFLAGS"], "")

    def test_package_requires_dependency_license_directory(self):
        pipeline = self.pipeline()
        license_path = self.root / "agent/collect/LICENSE.monitor-probe"
        license_path.parent.mkdir(parents=True, exist_ok=True)
        license_path.write_text("fixture MIT license\n")
        for name in ("packaging/README.md", *frp.SERVER_FILES, *frp.OVERVIEW_FILES, frp.INSTALL_SCRIPT):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("public operations fixture\n")
        pipeline.output.mkdir()
        directory = pipeline.output / "linux-amd64"
        directory.mkdir()
        for name in frp.BINARY_NAMES:
            (directory / name).write_bytes(b"fixture-binary")
        (directory / "BUILD.json").write_text(json.dumps({"target": "linux/amd64", "source_date_epoch": 1234567890}))
        # Without monitor/store/licenses, packaging must fail rather than omit licenses.
        with mock.patch.object(pipeline, "build", return_value={"output_dirs": [str(directory)]}):
            with self.assertRaises(frp.PipelineError):
                pipeline.package()

    def test_packages_are_deterministic_allowlisted_and_checksummed(self):
        pipeline = self.pipeline()
        for name in ("packaging/README.md", *frp.SERVER_FILES, *frp.OVERVIEW_FILES, frp.INSTALL_SCRIPT):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("public operations fixture\n")
        license_path = self.root / "agent/collect/LICENSE.monitor-probe"
        license_path.parent.mkdir(parents=True, exist_ok=True)
        license_path.write_text("fixture MIT license\n")
        sqlite_license = self.root / "monitor/store/licenses/sqlite/LICENSE"
        sqlite_license.parent.mkdir(parents=True)
        sqlite_license.write_text("fixture BSD license\n")
        (sqlite_license.parent / "private.env").write_text("do-not-package")
        vm_license = self.root / "monitor/store/licenses/VictoriaMetrics/LICENSE"
        vm_license.parent.mkdir(parents=True)
        vm_license.write_text("fixture Apache license\n")
        for name in ("NOTICE", "LICENSE.txt", "LICENSE.libyaml", "TSDB-SOURCES.md"):
            (vm_license.parent / name).write_text("fixture extra notice\n")
        (self.root / ".env").write_text("PRIVATE_KEY=do-not-package\n")
        pipeline.output.mkdir()
        dirs = []
        for target in ("linux/amd64", "linux/arm64"):
            directory = pipeline.output / target.replace("/", "-")
            directory.mkdir()
            for name in frp.BINARY_NAMES:
                (directory / name).write_bytes(f"fixture {name} {target}".encode())
            (directory / "BUILD.json").write_text(json.dumps({"target": target, "source_date_epoch": 1234567890}))
            (directory / ".env").write_text("do-not-package")
            dirs.append(str(directory))
        with mock.patch.object(pipeline, "build", return_value={"output_dirs": dirs}):
            first = pipeline.package()
            original = [Path(path).read_bytes() for path in first["packages"]]
            second = pipeline.package()
        self.assertEqual(original, [Path(path).read_bytes() for path in second["packages"]])
        names = [f"{prefix}-v1.2.3-linux-{arch}.tar.gz" for prefix in ("frp-plus", "frp-plus-overview") for arch in ("amd64", "arm64")]
        self.assertEqual([Path(path).name for path in first["packages"]], names)
        self.assertEqual([line.split("  ")[1] for line in Path(first["checksums"]).read_text().splitlines()], names)
        agents = {"install/frp-plus-agent-linux-amd64", "install/frp-plus-agent-linux-arm64"}
        fixture = b"public operations fixture\n"
        for index, package in enumerate(first["packages"]):
            target = ("linux/amd64", "linux/arm64")[index % 2]
            program, files, others = (("frp-plus-server", frp.SERVER_FILES, frp.OVERVIEW_FILES) if index < 2
                                      else ("frp-plus-overview", frp.OVERVIEW_FILES, frp.SERVER_FILES))
            with tarfile.open(package, "r:gz") as archive:
                modes = {"/".join(Path(member.name).parts[1:]): member.mode for member in archive.getmembers()}
                members = {"/".join(Path(member.name).parts[1:]): archive.extractfile(member).read() for member in archive.getmembers()}
            # The top level becomes the installation directory: the program, what
            # the server hands to the nodes, and one directory for the rest.
            self.assertEqual({name.split("/")[0] for name in members}, {program, "share"} | ({"install"} if index < 2 else set()))
            self.assertEqual(members[program], f"fixture {program} {target}".encode())
            if index < 2:
                self.assertEqual({name for name in members if name.startswith("install/")}, {"install/agent.sh", "install/SHA256SUMS"} | agents)
                self.assertEqual(members["install/agent.sh"], fixture)
                for agent in ("linux/amd64", "linux/arm64"):
                    name = "frp-plus-agent-" + agent.replace("/", "-")
                    self.assertEqual(members["install/" + name], f"fixture frp-plus-agent {agent}".encode())
                    self.assertIn(f"{hashlib.sha256(members['install/' + name]).hexdigest()}  {name}\n", members["install/SHA256SUMS"].decode())
                self.assertEqual(len(members["install/SHA256SUMS"].decode().splitlines()), 2)
            self.assertEqual({name for name, mode in modes.items() if mode == 0o755}, {program} | (agents if index < 2 else set()))
            for name in ("packaging/README.md", *files):
                self.assertEqual(members["share/" + name], fixture)
            for name in others:
                self.assertNotIn("share/" + name, members)
            self.assertEqual(members["share/LICENSE.monitor-probe"], b"fixture MIT license\n")
            self.assertEqual(members["share/licenses/sqlite/LICENSE"], b"fixture BSD license\n")
            self.assertEqual(members["share/licenses/VictoriaMetrics/LICENSE"], b"fixture Apache license\n")
            for name in ("NOTICE", "LICENSE.txt", "LICENSE.libyaml", "TSDB-SOURCES.md"):
                self.assertEqual(members["share/licenses/VictoriaMetrics/" + name], b"fixture extra notice\n")
            self.assertEqual(json.loads(members["share/BUILD.json"])["target"], target)
            self.assertNotIn("share/.env", members)
            self.assertNotIn(b"do-not-package", b"".join(members.values()))
            # The list is checked from the installation directory and covers every other file.
            listed = dict(reversed(line.split("  ", 1)) for line in members["share/SHA256SUMS"].decode().splitlines())
            self.assertEqual(listed, {name: hashlib.sha256(data).hexdigest() for name, data in members.items() if name != "share/SHA256SUMS"})


if __name__ == "__main__":
    unittest.main()
