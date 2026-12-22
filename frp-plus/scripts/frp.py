#!/usr/bin/env python3
"""Prepare, test and build the pinned FRP Plus overlay."""
from __future__ import annotations

import argparse
import contextlib
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import tomllib

ROOT = Path(__file__).resolve().parents[1]
OFFICIAL_REPOSITORY = "https://github.com/fatedier/frp.git"
OVERLAYS = ("agent", "monitor", "shared", "web", "overview")
# Product name, Go package and build tag. The overview is a separate program in
# the same module: it reuses the embedded web application but links no FRP code.
BINARIES = (
    ("frp-plus-agent", "./cmd/frpc", "frpc"),
    ("frp-plus-server", "./cmd/frps", "frps"),
    ("frp-plus-overview", "./extension/frpmonitor/overview/cmd/frp-plus-overview", ""),
)
BINARY_NAMES = tuple(name for name, _, _ in BINARIES)
CONFIG_KEYS = {"FRP_MONITOR_CACHE_DIR", "FRP_MONITOR_OUTPUT_DIR", "FRP_MONITOR_UPSTREAM_MIRROR"}
# The top level of a package is the installation directory, so it holds only what
# runs or is served there. Everything else goes to share/ under its path in this
# repository, which is how ops.py finds its files in both places.
COMMON_FILES = ("LICENSE", "THIRD_PARTY_NOTICES.md", "upstream.lock", "packaging/README.md")
SERVER_FILES = (
    "scripts/ops.py", "scripts/local.py", "monitor/control/schema.sql", ".env.example",
    "packaging/nginx.conf.example", "packaging/nginx-vhost.conf.example",
)
OVERVIEW_FILES = ("packaging/overview.example.json", "packaging/nginx-overview.conf.example")
README_HEAD = "frp-plus P4: {baseline}.\nInstallation and operations: share/packaging/README.md.\n"
README_TAIL = "Build provenance and exact Go version: share/BUILD.json. To check the files: sha256sum -c share/SHA256SUMS\n"
SERVER_README = (
    "frp-plus-server retains the native frps CLI and configuration.\n"
    "Monitoring is opt-in via --plus-config; use private credentials and verified TLS.\n"
    "SQLite control storage is required; embedded history is optional. Administration uses GitHub OAuth only.\n"
    "Nodes install frp-plus-agent with install/agent.sh, served by the monitor's reverse proxy.\n"
    "The tools in share/scripts require Python 3.11+.\n"
)
OVERVIEW_README = "frp-plus-overview is a read-only page merging the public data of several monitors.\n"
# Packaged as install/agent.sh, next to the agent programs it downloads.
INSTALL_SCRIPT = "packaging/install-agent.sh"
BASELINE = "P4 native forwarding, private frps metrics, standalone host monitoring and regional overview"
LOCK_KEYS = {"schema_version", "repository", "tag", "tag_object", "commit", "license"}
NATIVE_TESTS = (
    "./pkg/config/...", "./pkg/msg/...", "./pkg/util/...", "./pkg/metrics/...",
    "./pkg/auth/...", "./pkg/proto/...", "./pkg/transport/...", "./pkg/plugin/...",
    "./client/...", "./server/...", "./cmd/frpc/sub/...", "./extension/frpmonitor/...",
)


class PipelineError(Exception):
    pass


def load_lock(root: Path) -> dict:
    value = tomllib.loads((root / "upstream.lock").read_text(encoding="utf-8"))
    if set(value) != LOCK_KEYS or value["schema_version"] != 1:
        raise PipelineError("upstream.lock must contain exactly the schema_version=1 fields")
    return value


def read_config(root: Path, environ: dict | None = None) -> dict:
    """Read only literal allowlisted assignments. Never source or interpolate .env."""
    env = os.environ if environ is None else environ
    values = {}
    path = root / ".env"
    if path.exists():
        for line in path.read_text(encoding="utf-8").splitlines():
            line = line.strip()
            if line.startswith("export "):
                line = line[7:].lstrip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            key, value = line.split("=", 1)
            key = key.strip()
            if key not in CONFIG_KEYS or key in env:
                continue
            value = value.strip()
            if value.startswith(("'", '"')):
                if len(value) < 2 or value[-1] != value[0]:
                    raise PipelineError(f"Invalid quoted literal for {key}")
                value = value[1:-1]
            else:
                value = value.split(" #", 1)[0].rstrip()
            values[key] = value
    values.update({key: env[key] for key in CONFIG_KEYS if key in env})
    if values.get("FRP_MONITOR_UPSTREAM_MIRROR") == "":
        values.pop("FRP_MONITOR_UPSTREAM_MIRROR")
    for key, value in values.items():
        if not value or any(ord(char) < 32 for char in value) or "$" in value or "`" in value:
            raise PipelineError(f"{key} must be a nonempty literal without shell expansion")
    return values


def safe_directory(root: Path, raw: str, area: str) -> Path:
    # Generated files stay inside the ignored project areas, which the pipeline
    # deletes and recreates. A value from .env must not point it anywhere else.
    path, permitted = Path(os.path.normpath(root / raw)), root / area
    if path != permitted and permitted not in path.parents:
        raise PipelineError(f"Generated directory must be inside {permitted}")
    return path


def clean_environment() -> dict:
    env = dict(os.environ)
    for name in list(env):
        if name.startswith("GIT_"):
            env.pop(name)
    env.update({"GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_NO_REPLACE_OBJECTS": "1"})
    return env


def run(command: list[str], *, cwd: Path | None = None, env: dict | None = None, capture: bool = True) -> str:
    result = subprocess.run(command, cwd=cwd, env=env, stdout=subprocess.PIPE if capture else sys.stderr,
                            stderr=subprocess.PIPE if capture else sys.stderr, text=True)
    if result.returncode:
        # Commands never contain token values. Do not echo local .env contents.
        detail = (result.stderr or "").strip()
        raise PipelineError(f"{command[0]} {command[1] if len(command) > 1 else ''} failed ({result.returncode})"
                            + (f": {detail}" if detail else ""))
    return result.stdout.strip() if capture else ""


def digest(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def patch_inputs(root: Path) -> list[tuple[str, bytes]]:
    names = [line.strip() for line in (root / "patches" / "series").read_text(encoding="utf-8").splitlines()]
    return [(name, (root / "patches" / name).read_bytes()) for name in names if name and not name.startswith("#")]


def overlay_inputs(root: Path) -> dict[str, tuple[bytes, int]]:
    result = {}
    for name in OVERLAYS:
        for path in sorted((root / name).rglob("*")):
            if path.is_file():
                result[path.relative_to(root).as_posix()] = (path.read_bytes(), 0o755 if path.stat().st_mode & 0o111 else 0o644)
    return result


def extract_archive(data: bytes, destination: Path) -> None:
    """Unpack a Git archive of a pinned revision. Its content is trusted by commit ID."""
    destination.mkdir(parents=True, exist_ok=True)
    if subprocess.run(["tar", "-xf", "-", "-C", str(destination)], input=data, check=False).returncode:
        raise PipelineError("Cannot extract the source archive")


class Pipeline:
    def __init__(self, root: Path = ROOT, environ: dict | None = None):
        self.root = root.resolve()
        self.lock = load_lock(self.root)
        config = read_config(self.root, environ)
        self.cache = safe_directory(self.root, config.get("FRP_MONITOR_CACHE_DIR", ".cache"), ".cache")
        self.output = safe_directory(self.root, config.get("FRP_MONITOR_OUTPUT_DIR", "dist"), "dist")
        self.origin = config.get("FRP_MONITOR_UPSTREAM_MIRROR", self.lock["repository"])
        if "://" not in self.origin:
            # A mirror without a URL scheme is a local repository, relative to the project.
            # Any mirror serves: what it returns is checked against the locked object IDs.
            self.origin = str((self.root / self.origin).resolve())
        self.git_env = clean_environment()
        self.git_env["GIT_CEILING_DIRECTORIES"] = str(self.cache)
        self.source = self.cache / "upstream" / "worktree"
        self.repository = self.cache / "upstream" / "repository.git"

    @contextlib.contextmanager
    def exclusive(self):
        import fcntl
        self.cache.mkdir(parents=True, exist_ok=True)
        with (self.cache / ".pipeline.lock").open("a") as handle:
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as exc:
                raise PipelineError("Another frp-plus pipeline is using this cache") from exc
            yield

    def git(self, *args: str) -> str:
        return run(["git", "--git-dir", str(self.repository), *args], env=self.git_env)

    def verify_identity(self) -> None:
        # Object IDs are content hashes: a tag and commit with the locked IDs are the locked source.
        tag = "refs/tags/" + self.lock["tag"]
        found = (self.git("rev-parse", "--verify", tag), self.git("rev-parse", "--verify", tag + "^{commit}"))
        if found != (self.lock["tag_object"], self.lock["commit"]):
            raise PipelineError("Upstream tag does not match upstream.lock")

    def fetch(self) -> None:
        if not self.repository.exists():
            self.repository.parent.mkdir(parents=True, exist_ok=True)
            run(["git", "init", "--bare", str(self.repository)], env=self.git_env)
        try:
            self.verify_identity()
            return
        except PipelineError:
            pass
        tag = "refs/tags/" + self.lock["tag"]
        print("Fetching pinned FRP source...", file=sys.stderr, flush=True)
        self.git("fetch", "--depth=1", "--no-tags", "--force", self.origin, "+" + tag + ":" + tag)
        self.verify_identity()

    def prepare(self) -> dict:
        # Remove the old published tree first: a failed prepare never leaves a stale usable tree.
        if self.source.exists():
            shutil.rmtree(self.source)
        patches = patch_inputs(self.root)
        overlays = overlay_inputs(self.root)
        self.fetch()
        epoch = int(self.git("show", "-s", "--format=%ct", self.lock["commit"]))
        metadata = {"schema_version": 1, "upstream": self.lock, "implementation": BASELINE,
                    "pipeline_sha256": digest(Path(__file__).read_bytes()),
                    "source_date_epoch": epoch,
                    "patches": {name: digest(data) for name, data in patches},
                    "overlays": {name: digest(data) for name, (data, _) in sorted(overlays.items())}}
        staging = Path(tempfile.mkdtemp(prefix=".prepare-", dir=self.repository.parent))
        try:
            archive = subprocess.run(["git", "--git-dir", str(self.repository), "archive", self.lock["commit"]],
                                     env=self.git_env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
            if archive.returncode:
                raise PipelineError("Cannot archive pinned upstream source")
            extract_archive(archive.stdout, staging)
            for name, _ in patches:
                run(["git", "apply", str(self.root / "patches" / name)], cwd=staging, env=self.git_env)
            for name, (data, mode) in overlays.items():
                target = staging / "extension" / "frpmonitor" / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(data)
                target.chmod(mode)
            (staging / ".frp-monitor.json").write_text(json.dumps(metadata, sort_keys=True, indent=2) + "\n", encoding="utf-8")
            os.replace(staging, self.source)
        finally:
            if staging.exists():
                shutil.rmtree(staging)
        return {"source_dir": str(self.source), **metadata}

    def go_environment(self) -> dict:
        env = dict(os.environ)
        # Do not let ambient Go flags, workspaces, module fetch/verification settings
        # or automatic toolchain downloads change the build.
        for name in ("GOOS", "GOARCH", "GOAMD64", "GOARM", "GOARM64", "GO386", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64",
                     "GOEXPERIMENT", "GOFIPS140", "GODEBUG", "GOFLAGS", "GOWORK", "GOENV", "GOTOOLCHAIN",
                     "GOPATH", "GOPROXY", "GOSUMDB", "GONOPROXY", "GONOSUMDB", "GOPRIVATE", "GOVCS"):
            env.pop(name, None)
        env.update({"CGO_ENABLED": "0", "GOTOOLCHAIN": "local", "GOWORK": "off", "GOENV": "off", "GOFLAGS": "",
                    "GOCACHE": str(self.cache / "go-build"), "GOMODCACHE": str(self.cache / "go-mod"),
                    "FRP_MONITOR_COLLECT_FIXTURES": str(self.root / "tests/fixtures/collect/cases.json")})
        return env

    def test(self) -> dict:
        prepared = self.prepare()
        env = self.go_environment()
        run(["go", "test", "-mod=readonly", "-trimpath", "-buildvcs=false", *NATIVE_TESTS], cwd=self.source, env=env, capture=False)
        return {"source_dir": prepared["source_dir"], "implementation": BASELINE, "tested": [*NATIVE_TESTS]}

    def web_assets(self) -> dict:
        """Build and verify both native dashboards; never silently select the noweb build tag."""
        node = run(["node", "--version"])
        npm = run(["npm", "--version"])
        inputs = {}
        for path in sorted((self.source / "web").rglob("*")):
            if {"node_modules", "dist"}.intersection(path.relative_to(self.source / "web").parts):
                continue
            if path.is_file():
                inputs[path.relative_to(self.source).as_posix()] = digest(path.read_bytes())
        key = digest(json.dumps({"files": inputs, "node": node, "npm": npm}, sort_keys=True).encode())
        parent = self.cache / "web-assets"
        parent.mkdir(parents=True, exist_ok=True)
        cached = parent / key

        def inventory(directory: Path) -> dict:
            hashes = {}
            for workspace in ("frpc", "frps"):
                web = directory / workspace
                if not (web / "index.html").is_file():
                    raise PipelineError("Native dashboard cache is incomplete")
                for path in sorted(web.rglob("*")):
                    if path.is_file():
                        hashes[path.relative_to(directory).as_posix()] = digest(path.read_bytes())
            return hashes

        valid = False
        if cached.exists():
            try:
                manifest = json.loads((cached / "ASSETS.json").read_bytes())
                valid = isinstance(manifest, dict) and manifest["input_sha256"] == key and manifest["files"] == inventory(cached)
            except (PipelineError, KeyError, ValueError, OSError):
                pass
            if not valid:
                shutil.rmtree(cached)
        if not valid:
            print("Building original frpc and frps dashboard resources...", file=sys.stderr, flush=True)
            npm_env = dict(os.environ)
            npm_env.pop("NODE_OPTIONS", None)
            npm_env["NODE_ENV"] = "development"
            npm_env["npm_config_cache"] = str(self.cache / "npm")
            npm_env["npm_config_update_notifier"] = "false"
            run(["npm", "ci", "--no-audit", "--no-fund"], cwd=self.source / "web", env=npm_env, capture=False)
            for workspace in ("frpc", "frps"):
                run(["npm", "run", "build", "--workspace", workspace], cwd=self.source / "web", env=npm_env, capture=False)
            temporary = Path(tempfile.mkdtemp(prefix=".assets-", dir=parent))
            try:
                for workspace in ("frpc", "frps"):
                    shutil.copytree(self.source / "web" / workspace / "dist", temporary / workspace)
                manifest = {"input_sha256": key, "node_version": node, "npm_version": npm, "files": inventory(temporary)}
                (temporary / "ASSETS.json").write_text(json.dumps(manifest, sort_keys=True, indent=2) + "\n", encoding="utf-8")
                os.replace(temporary, cached)
            finally:
                if temporary.exists():
                    shutil.rmtree(temporary)
        for workspace in ("frpc", "frps"):
            destination = self.source / "web" / workspace / "dist"
            if destination.exists():
                shutil.rmtree(destination)
            shutil.copytree(cached / workspace, destination)
        return manifest

    def build(self, targets: list[str] | None = None, native: bool = False) -> dict:
        prepared = self.prepare()
        env = self.go_environment()
        toolchain = run(["go", "env", "GOVERSION"], cwd=self.source, env=env)
        if native:
            targets = [run(["go", "env", "GOHOSTOS"], cwd=self.source, env=env) + "/" +
                       run(["go", "env", "GOHOSTARCH"], cwd=self.source, env=env)]
        elif not targets:
            targets = ["linux/amd64", "linux/arm64"]
        if any(not re.fullmatch(r"(linux|darwin)/(amd64|arm64)", target) for target in targets):
            raise PipelineError("Supported targets are Linux/macOS amd64/arm64")
        assets = self.web_assets()
        self.output.mkdir(parents=True, exist_ok=True)
        products = []
        for target in dict.fromkeys(targets):
            goos, goarch = target.split("/")
            destination = self.output / f"{goos}-{goarch}"
            if destination.exists() and not (destination / "BUILD.json").is_file():
                raise PipelineError("Refusing to replace an unowned build output directory")
            staging = Path(tempfile.mkdtemp(prefix=".build-", dir=self.output))
            try:
                target_env = {**env, "GOOS": goos, "GOARCH": goarch, "SOURCE_DATE_EPOCH": str(prepared["source_date_epoch"])}
                for name, package, tag in BINARIES:
                    print(f"Building {name} ({target}, P4 monitoring)...", file=sys.stderr, flush=True)
                    run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-ldflags=-buildid=",
                         *(("-tags", tag) if tag else ()), "-o", str(staging / name), package], cwd=self.source, env=target_env, capture=False)
                manifest = {key: value for key, value in prepared.items() if key != "source_dir"}
                manifest.update({"target": target, "go_version": toolchain, "native_web_assets": assets,
                                 "binaries": {name: digest((staging / name).read_bytes()) for name in BINARY_NAMES}})
                (staging / "BUILD.json").write_text(json.dumps(manifest, sort_keys=True, indent=2) + "\n", encoding="utf-8")
                if destination.exists():
                    shutil.rmtree(destination)
                os.replace(staging, destination)
                products.append(str(destination))
            finally:
                if staging.exists():
                    shutil.rmtree(staging)
        return {"implementation": BASELINE, "go_version": toolchain, "output_dirs": products}

    def archive(self, basename: str, payload: dict[str, bytes], mtime: int) -> Path:
        """Write a deterministic tar.gz whose single top directory is basename."""
        path = self.output / (basename + ".tar.gz")
        descriptor, temporary = tempfile.mkstemp(prefix=".package-", dir=self.output)
        try:
            with os.fdopen(descriptor, "wb") as stream:
                with gzip.GzipFile(filename="", mode="wb", fileobj=stream, mtime=0) as zipped:
                    with tarfile.open(fileobj=zipped, mode="w") as archive:
                        for name, data in sorted(payload.items()):
                            info = tarfile.TarInfo(basename + "/" + name)
                            info.size = len(data)
                            info.mode = 0o755 if Path(name).name.startswith("frp-plus-") else 0o644
                            info.mtime = mtime
                            archive.addfile(info, io.BytesIO(data))
            os.replace(temporary, path)
        finally:
            Path(temporary).unlink(missing_ok=True)
        return path

    def package(self) -> dict:
        built = self.build()
        sources = [Path(directory) for directory in built["output_dirs"]]
        manifests = [json.loads((source / "BUILD.json").read_bytes()) for source in sources]
        # The agent runs on the nodes, not next to the server, and a region's
        # nodes can be of either architecture. So every server package carries the
        # agents of all targets in install/, the directory the monitor's reverse
        # proxy serves to the install script, and no agent at its top level.
        install = {f"frp-plus-agent-{manifest['target'].replace('/', '-')}": (source / "frp-plus-agent").read_bytes()
                   for source, manifest in zip(sources, manifests)}
        install["SHA256SUMS"] = "".join(f"{digest(data)}  {name}\n" for name, data in sorted(install.items())).encode("utf-8")
        install["agent.sh"] = (self.root / INSTALL_SCRIPT).read_bytes()
        install = {"install/" + name: data for name, data in install.items()}
        licenses = {"LICENSE.monitor-probe": (self.root / "agent/collect/LICENSE.monitor-probe").read_bytes()}
        license_dir = self.root / "monitor/store/licenses"
        license_names = {"LICENSE.txt", "LICENSE.libyaml", "NOTICE", "LICENSE", "LICENSE-SQLITE", "LICENSE-SQLITE_VEC", "LICENSE-3RD-PARTY.md", "AUTHORS", "PATENTS", "SOURCES.md", "TSDB-SOURCES.md"}
        if not license_dir.is_dir():
            raise PipelineError("Missing dependency license directory: monitor/store/licenses")
        for license_path in sorted(license_dir.rglob("*")):
            if license_path.name in license_names:
                licenses["licenses/" + license_path.relative_to(license_dir).as_posix()] = license_path.read_bytes()
        packages = []
        # The overview runs on a machine of its own, so it has a package of its own.
        for prefix, program, files, extra, readme in (
                ("frp-plus", "frp-plus-server", SERVER_FILES, install, SERVER_README),
                ("frp-plus-overview", "frp-plus-overview", OVERVIEW_FILES, {}, OVERVIEW_README)):
            for source, manifest in zip(sources, manifests):
                share = {**licenses, "BUILD.json": (source / "BUILD.json").read_bytes(),
                         "README.txt": (README_HEAD.format(baseline=BASELINE) + readme + README_TAIL).encode("utf-8")}
                share.update({name: (self.root / name).read_bytes() for name in (*COMMON_FILES, *files)})
                payload = {program: (source / program).read_bytes(), **extra, **{"share/" + name: data for name, data in share.items()}}
                payload["share/SHA256SUMS"] = "".join(f"{digest(data)}  {name}\n" for name, data in sorted(payload.items())).encode("utf-8")
                basename = f"{prefix}-{self.lock['tag']}-{manifest['target'].replace('/', '-')}"
                packages.append(str(self.archive(basename, payload, manifest["source_date_epoch"])))
        checksum = self.output / "SHA256SUMS"
        checksum.write_text("".join(f"{digest(Path(path).read_bytes())}  {Path(path).name}\n" for path in packages), encoding="utf-8")
        return {"implementation": BASELINE, "packages": packages, "checksums": str(checksum)}


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="command", required=True)
    for name in ("prepare", "test", "package"):
        subparsers.add_parser(name)
    build = subparsers.add_parser("build")
    group = build.add_mutually_exclusive_group()
    group.add_argument("--native", action="store_true", help="Build binaries for the current host for smoke tests")
    group.add_argument("--target", action="append", help="Target OS/architecture (default: both Linux architectures)")
    args = parser.parse_args(argv)
    try:
        pipeline = Pipeline()
        with pipeline.exclusive():
            result = pipeline.build(args.target, args.native) if args.command == "build" else getattr(pipeline, args.command)()
        print(json.dumps(result, sort_keys=True, indent=2))
        return 0
    except (PipelineError, OSError, ValueError) as exc:
        print(f"frp-plus: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
