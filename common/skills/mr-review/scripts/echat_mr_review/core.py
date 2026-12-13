from __future__ import annotations

from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterator, Sequence
import hashlib
import json
import os
import re
import secrets
import shlex
import shutil
import socket
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request


TOOL_NAME = "echat-mr-review"
SCHEMA_VERSION = 1
TASK_RE = re.compile(r"(?<![A-Z0-9_])(?<!J-)(?:T-\d+|EUTP-\d+)(?![A-Z0-9_])", re.IGNORECASE)
MAX_HTTP_RESPONSE_BYTES = 10 * 1024 * 1024
SCOPE_CONTRACT = (
    "Review only changes selected by each target's path, merge_base, head_ref, and scope. "
    "Other files may be read for context, but findings must be caused by an in-scope changed "
    "line or an explicitly listed untracked file."
)


class ReviewError(RuntimeError):
    pass


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


@dataclass(frozen=True)
class MrRef:
    url: str
    scheme: str
    host: str
    project_path: str
    repo: str
    iid: int

    @property
    def key(self) -> str:
        return f"{self.host}/{self.project_path}!{self.iid}"


def utc_now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


def parse_mr_url(url: str) -> MrRef:
    parsed = urllib.parse.urlparse(url)
    if parsed.scheme not in {"http", "https"} or not parsed.netloc:
        raise ReviewError(f"Invalid GitLab MR URL: {url}")
    match = re.fullmatch(r"/(.+)/-/merge_requests/(\d+)/?", parsed.path)
    if not match:
        raise ReviewError(f"Expected GitLab .../-/merge_requests/<iid> URL: {url}")
    project_path = urllib.parse.unquote(match.group(1)).strip("/")
    parts = project_path.split("/")
    if not parts or any(part in {"", ".", ".."} for part in parts):
        raise ReviewError(f"Unsafe GitLab project path: {project_path}")
    return MrRef(
        url=url,
        scheme=parsed.scheme,
        host=parsed.netloc,
        project_path=project_path,
        repo=parts[-1],
        iid=int(match.group(2)),
    )


def extract_task_id(text: str) -> str | None:
    ids = extract_task_ids([text])
    return ids[0] if len(ids) == 1 else None


def extract_task_ids(values: Sequence[str]) -> list[str]:
    found: list[str] = []
    for value in values:
        for match in TASK_RE.finditer(value or ""):
            task_id = match.group(0).upper()
            if task_id not in found:
                found.append(task_id)
    return found


def _run(
    args: Sequence[str],
    *,
    cwd: Path | None = None,
    timeout: float = 60,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    try:
        result = subprocess.run(
            list(args), cwd=cwd, text=True, capture_output=True, timeout=timeout, check=False
        )
    except FileNotFoundError as error:
        raise ReviewError(f"Command not found: {args[0]}") from error
    except subprocess.TimeoutExpired as error:
        raise ReviewError(f"Command timed out after {timeout:g}s: {' '.join(args)}") from error
    if check and result.returncode != 0:
        detail = (result.stderr or result.stdout).strip()
        raise ReviewError(f"Command failed ({result.returncode}): {' '.join(args)}\n{detail}")
    return result


def git(repo: Path, *args: str, timeout: float = 60, check: bool = True) -> subprocess.CompletedProcess[str]:
    return _run(["git", "-C", str(repo), *args], timeout=timeout, check=check)


def git_text(repo: Path, *args: str, timeout: float = 60) -> str:
    return git(repo, *args, timeout=timeout).stdout.strip()


def _nul_list(text: str) -> list[str]:
    return [value for value in text.split("\0") if value]


def _unique(values: Sequence[str]) -> list[str]:
    return list(dict.fromkeys(values))


def assert_git_repo(repo: Path) -> Path:
    resolved = repo.expanduser().resolve()
    if not resolved.exists():
        raise ReviewError(f"Repository does not exist: {resolved}")
    result = git(resolved, "rev-parse", "--git-dir", check=False)
    if result.returncode != 0:
        raise ReviewError(f"Not a Git repository: {resolved}")
    return resolved


def _safe_slug(value: str) -> str:
    slug = re.sub(r"[^A-Za-z0-9._-]+", "-", value).strip("-.")
    return slug or "repo"


def _lock_key(repo: Path) -> str:
    digest = hashlib.sha256(str(repo.resolve()).encode()).hexdigest()[:16]
    return f"{_safe_slug(repo.name)}-{digest}"


def _pid_alive(pid: int) -> bool:
    if pid <= 0:
        return False
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


@contextmanager
def repo_lock(lock_root: Path, repo: Path, timeout: float = 120, stale_after: float = 600) -> Iterator[None]:
    lock_root.mkdir(parents=True, exist_ok=True)
    lock_dir = lock_root / f"{_lock_key(repo)}.lock"
    nonce = secrets.token_hex(12)
    owner = {"pid": os.getpid(), "host": socket.gethostname(), "nonce": nonce, "created_at": utc_now()}
    deadline = time.monotonic() + timeout
    while True:
        try:
            lock_dir.mkdir()
        except FileExistsError:
            stale = False
            try:
                age = time.time() - lock_dir.stat().st_mtime
                current = json.loads((lock_dir / "owner.json").read_text(encoding="utf-8"))
                live_local_owner = current.get("host") == socket.gethostname() and _pid_alive(int(current.get("pid", 0)))
                stale = age > stale_after and not live_local_owner
            except (OSError, ValueError, json.JSONDecodeError, TypeError):
                stale = time.time() - lock_dir.stat().st_mtime > stale_after
            if stale:
                shutil.rmtree(lock_dir, ignore_errors=True)
                continue
            if time.monotonic() >= deadline:
                raise ReviewError(f"Timed out waiting for repository lock: {repo}")
            time.sleep(0.2)
            continue
        try:
            (lock_dir / "owner.json").write_text(json.dumps(owner), encoding="utf-8")
        except OSError as error:
            shutil.rmtree(lock_dir, ignore_errors=True)
            raise ReviewError(f"Cannot initialize repository lock {lock_dir}: {error}") from error
        break
    try:
        yield
    finally:
        try:
            current = json.loads((lock_dir / "owner.json").read_text(encoding="utf-8"))
            if current.get("nonce") == nonce:
                shutil.rmtree(lock_dir)
        except (OSError, json.JSONDecodeError):
            pass


def _atomic_json(path: Path, value: dict[str, Any]) -> None:
    temp = path.with_suffix(path.suffix + ".tmp")
    temp.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    temp.replace(path)


def history_root() -> Path:
    return Path(os.environ.get("MR_REVIEW_HISTORY_DIR") or Path.home() / ".local" / "state" / "mr-review")


def history_path(ref: MrRef) -> Path:
    root = history_root()
    host = _safe_slug(ref.host.replace(":", "_"))
    path = root.joinpath(host, *ref.project_path.split("/"), f"{ref.iid}.json")
    if not _is_within(path, root):
        raise ReviewError(f"Unsafe review history path for {ref.key}")
    return path


def load_previous_review(ref: MrRef, worktree: Path, head_sha: str) -> tuple[dict[str, Any] | None, str | None]:
    """The latest recorded review of this MR with facts that tell how it relates to the current head."""
    path = history_path(ref)
    if not path.is_file():
        return None, None
    try:
        record = _load_json(path)
        if not isinstance(record, dict) or not isinstance(record.get("head_sha"), str) or not isinstance(record.get("report"), str):
            raise ReviewError("unexpected record format")
    except ReviewError as error:
        return None, f"{ref.key}: previous review record is unusable and ignored ({error})"
    old_head = record["head_sha"]
    reachable = git(worktree, "cat-file", "-e", f"{old_head}^{{commit}}", check=False).returncode == 0
    return {
        "path": str(path),
        "head_sha": old_head,
        "reviewed_at": record.get("reviewed_at"),
        "same_head": old_head == head_sha,
        "head_reachable": reachable,
        "report": record["report"],
    }, None


def record_review(workspace: Path, report: str, urls: Sequence[str] = ()) -> dict[str, Any]:
    """Store the final report of each MR target of a prepared workspace as that MR's latest review."""
    manifest, root = _validated_manifest(workspace)
    context = _load_json(root / "review-context.json")
    targets = [item for item in context.get("targets", []) if item.get("kind") == "mr"]
    if urls:
        unknown = [url for url in urls if url not in {item["mr"]["url"] for item in targets}]
        if unknown:
            raise ReviewError(f"Not MR targets of this workspace: {', '.join(unknown)}")
        targets = [item for item in targets if item["mr"]["url"] in urls]
    if not targets:
        raise ReviewError("The workspace has no MR targets to record")
    if not report.strip():
        raise ReviewError("The review report is empty")
    recorded: list[str] = []
    for target in targets:
        ref = parse_mr_url(target["mr"]["url"])
        path = history_path(ref)
        path.parent.mkdir(parents=True, exist_ok=True)
        _atomic_json(
            path,
            {
                "head_sha": target["head_sha"],
                "target_branch": target["mr"]["target_branch"],
                "merge_base": target["merge_base"],
                "reviewed_at": utc_now(),
                "report": report,
            },
        )
        recorded.append(str(path))
    return {"workspace": str(root), "recorded": recorded}


class Workspace:
    def __init__(self, output_root: Path, kind: str, lock_root: Path):
        output_root = output_root.expanduser().resolve()
        output_root.mkdir(parents=True, exist_ok=True)
        stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
        self.workspace_id = f"review-{stamp}-{secrets.token_hex(4)}"
        self.root = output_root / self.workspace_id
        self.root.mkdir(mode=0o700)
        self.marker = self.root / ".echat-mr-review-workspace"
        self.marker.write_text(self.workspace_id + "\n", encoding="utf-8")
        self.manifest_path = self.root / "manifest.json"
        self.manifest: dict[str, Any] = {
            "schema_version": SCHEMA_VERSION,
            "tool": TOOL_NAME,
            "workspace_id": self.workspace_id,
            "kind": kind,
            "created_at": utc_now(),
            "root": str(self.root),
            "lock_root": str(lock_root.expanduser().resolve()),
            "worktrees": [],
            "artifacts": {},
        }
        self.save()

    def save(self) -> None:
        _atomic_json(self.manifest_path, self.manifest)

    def record_worktree(self, source_repo: Path, worktree: Path, refs: Sequence[str]) -> None:
        self.manifest["worktrees"].append(
            {"source_repo": str(source_repo), "path": str(worktree), "refs": list(refs)}
        )
        self.save()

    def record_artifacts(self, context_json: Path, context_markdown: Path) -> None:
        self.manifest["artifacts"] = {
            "review_context_json": str(context_json),
            "review_context_markdown": str(context_markdown),
        }
        self.save()


def _load_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as error:
        raise ReviewError(f"Cannot read JSON from {path}: {error}") from error


def _fetch_json(request: urllib.request.Request, *, timeout: float, label: str) -> dict[str, Any]:
    data = _fetch_json_value(request, timeout=timeout, label=label)
    if not isinstance(data, dict):
        raise ReviewError(f"{label} response is not a JSON object")
    return data


def _fetch_json_value(request: urllib.request.Request, *, timeout: float, label: str) -> Any:
    opener = urllib.request.build_opener(_NoRedirect())
    try:
        with opener.open(request, timeout=timeout) as response:
            content_length = response.headers.get("Content-Length")
            if content_length:
                try:
                    if int(content_length) > MAX_HTTP_RESPONSE_BYTES:
                        raise ReviewError(f"{label} response exceeds the size limit")
                except ValueError:
                    pass
            body = response.read(MAX_HTTP_RESPONSE_BYTES + 1)
    except (urllib.error.URLError, urllib.error.HTTPError, TimeoutError) as error:
        raise ReviewError(f"{label} request failed: {error}") from error
    if len(body) > MAX_HTTP_RESPONSE_BYTES:
        raise ReviewError(f"{label} response exceeds the size limit")
    try:
        data = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ReviewError(f"{label} response is not valid UTF-8 JSON: {error}") from error
    return data


def load_gitlab_metadata(path: Path | None, ref: MrRef) -> dict[str, Any] | None:
    if path is None:
        return None
    data = _load_json(path)
    if isinstance(data, dict) and any(key in data for key in ("target_branch", "source_branch", "title")):
        return data
    if isinstance(data, dict):
        items = data.get("items", data)
        if isinstance(items, dict):
            for key in (ref.url, ref.key, f"{ref.project_path}!{ref.iid}", f"{ref.repo}!{ref.iid}"):
                value = items.get(key)
                if isinstance(value, dict):
                    return value
    raise ReviewError(f"No GitLab metadata entry for {ref.key} in {path}")


def fetch_gitlab_metadata(
    ref: MrRef,
    *,
    token: str | None,
    timeout: float,
    offline: bool,
) -> tuple[dict[str, Any] | None, str | None]:
    if offline:
        return None, "GitLab metadata skipped in offline mode"
    project = urllib.parse.quote(ref.project_path, safe="")
    api_url = f"{ref.scheme}://{ref.host}/api/v4/projects/{project}/merge_requests/{ref.iid}"
    headers = {"Accept": "application/json", "User-Agent": f"{TOOL_NAME}/1.0"}
    if token:
        headers["PRIVATE-TOKEN"] = token
    api_error = "unknown error"
    try:
        return _fetch_json(
            urllib.request.Request(api_url, headers=headers),
            timeout=timeout,
            label="GitLab API",
        ), None
    except ReviewError as error:
        api_error = str(error)

    glab = shutil.which("glab")
    if glab:
        result = _run(
            [glab, "api", "--hostname", ref.host, f"/projects/{project}/merge_requests/{ref.iid}"],
            timeout=timeout,
            check=False,
        )
        if result.returncode == 0:
            try:
                data = json.loads(result.stdout)
                if isinstance(data, dict):
                    return data, None
            except json.JSONDecodeError:
                pass
        glab_error = (result.stderr or result.stdout).strip() or f"exit {result.returncode}"
        return None, f"GitLab API failed ({api_error}); glab fallback failed ({glab_error})"
    return None, f"GitLab API failed ({api_error}); glab is unavailable"


DISCUSSIONS_PER_PAGE = 100
MAX_DISCUSSION_PAGES = 100


def compact_head_pipeline(raw: Any, head_sha: str) -> dict[str, Any] | None:
    """Keep compact GitLab head_pipeline fields and whether it matches head_sha."""
    if not isinstance(raw, dict):
        return None
    sha = str(raw.get("sha") or "").strip() or None
    status = str(raw.get("status") or "").strip() or None
    web_url = str(raw.get("web_url") or "").strip() or None
    return {
        "id": raw.get("id"),
        "status": status,
        "sha": sha,
        "web_url": web_url,
        "matches_head": bool(sha) and sha == head_sha,
    }


def _is_green_head_pipeline(head_pipeline: dict[str, Any] | None) -> bool:
    return (
        isinstance(head_pipeline, dict)
        and head_pipeline.get("status") == "success"
        and head_pipeline.get("matches_head") is True
    )


def compact_discussions(raw: Sequence[Any]) -> list[dict[str, Any]]:
    """Keep non-system notes of each discussion in a compact form."""
    result: list[dict[str, Any]] = []
    for discussion in raw:
        if not isinstance(discussion, dict):
            continue
        notes: list[dict[str, Any]] = []
        resolvable = False
        resolved = True
        for note in discussion.get("notes") or []:
            if not isinstance(note, dict) or note.get("system"):
                continue
            author = note.get("author") if isinstance(note.get("author"), dict) else {}
            entry: dict[str, Any] = {
                "author": author.get("username"),
                "author_name": author.get("name"),
                "created_at": note.get("created_at"),
                "body": note.get("body") or "",
            }
            position = note.get("position")
            if isinstance(position, dict):
                path = position.get("new_path") or position.get("old_path")
                line = position.get("new_line") or position.get("old_line")
                if path:
                    entry["position"] = {"path": path, "line": line}
            if note.get("resolvable"):
                resolvable = True
                resolved = resolved and bool(note.get("resolved"))
            notes.append(entry)
        if notes:
            result.append(
                {
                    "id": discussion.get("id"),
                    "resolvable": resolvable,
                    "resolved": resolved if resolvable else None,
                    "notes": notes,
                }
            )
    return result


def fetch_gitlab_discussions(
    ref: MrRef,
    *,
    token: str | None,
    timeout: float,
    offline: bool,
) -> tuple[list[dict[str, Any]] | None, str | None]:
    if offline:
        return None, "GitLab discussions skipped in offline mode"
    project = urllib.parse.quote(ref.project_path, safe="")
    path = f"/projects/{project}/merge_requests/{ref.iid}/discussions"
    headers = {"Accept": "application/json", "User-Agent": f"{TOOL_NAME}/1.0"}
    if token:
        headers["PRIVATE-TOKEN"] = token

    def collect(fetch_page) -> list[Any]:
        items: list[Any] = []
        for page in range(1, MAX_DISCUSSION_PAGES + 1):
            data = fetch_page(f"{path}?per_page={DISCUSSIONS_PER_PAGE}&page={page}")
            if not isinstance(data, list):
                raise ReviewError("discussions response is not a JSON array")
            items.extend(data)
            if len(data) < DISCUSSIONS_PER_PAGE:
                return items
        raise ReviewError(f"more than {MAX_DISCUSSION_PAGES} pages of discussions")

    def via_api(page_path: str) -> Any:
        request = urllib.request.Request(f"{ref.scheme}://{ref.host}/api/v4{page_path}", headers=headers)
        return _fetch_json_value(request, timeout=timeout, label="GitLab API")

    api_error = "unknown error"
    try:
        return compact_discussions(collect(via_api)), None
    except ReviewError as error:
        api_error = str(error)

    glab = shutil.which("glab")
    if not glab:
        return None, f"GitLab discussions API failed ({api_error}); glab is unavailable"

    def via_glab(page_path: str) -> Any:
        result = _run([glab, "api", "--hostname", ref.host, page_path], timeout=timeout, check=False)
        if result.returncode != 0:
            detail = (result.stderr or result.stdout).strip() or f"exit {result.returncode}"
            raise ReviewError(detail)
        try:
            return json.loads(result.stdout)
        except json.JSONDecodeError as error:
            raise ReviewError(f"glab response is not valid JSON: {error}") from error

    try:
        return compact_discussions(collect(via_glab)), None
    except ReviewError as error:
        return None, f"GitLab discussions API failed ({api_error}); glab fallback failed ({error})"


def preferred_base(repo: Path) -> str:
    candidates = ["origin/HEAD", "origin/master", "origin/main", "origin/stage", "origin/develop", "master", "main", "stage", "develop"]
    for candidate in candidates:
        if git(repo, "rev-parse", "--verify", f"{candidate}^{{commit}}", check=False).returncode == 0:
            return candidate
    raise ReviewError(f"Cannot find a base branch in {repo}; pass --base explicitly")


def merge_base(repo: Path, head: str, base: str) -> str:
    result = git(repo, "merge-base", head, base, check=False)
    value = result.stdout.strip()
    if result.returncode != 0 or not value:
        raise ReviewError(f"Cannot resolve merge-base for {head} and {base} in {repo}")
    return value


def repository_state(repo: Path, merge_base_sha: str, head_ref: str, scope: str) -> dict[str, Any]:
    status = git(repo, "status", "--porcelain=v1", "--untracked-files=all").stdout.rstrip()
    untracked = _nul_list(git(repo, "ls-files", "--others", "--exclude-standard", "-z").stdout)
    branch = _nul_list(git(repo, "diff", "--name-only", "-z", f"{merge_base_sha}..{head_ref}", "--").stdout)
    staged = _nul_list(git(repo, "diff", "--cached", "--name-only", "-z", "--").stdout)
    unstaged = _nul_list(git(repo, "diff", "--name-only", "-z", "--").stdout)
    if scope == "branch":
        in_scope = branch
    elif scope == "working-tree":
        in_scope = _unique([*staged, *unstaged, *untracked])
    elif scope == "all":
        in_scope = _unique([*branch, *staged, *unstaged, *untracked])
    else:
        raise ReviewError(f"Unknown scope: {scope}")
    commands: list[str] = []
    quoted_repo = _shell_quote(str(repo))
    if scope in {"branch", "all"}:
        commands.append(f"git -C {quoted_repo} diff --find-renames {merge_base_sha}..{head_ref} --")
    if scope in {"working-tree", "all"}:
        commands.extend(
            [
                f"git -C {quoted_repo} diff --cached --find-renames --",
                f"git -C {quoted_repo} diff --find-renames --",
            ]
        )
    return {
        "status": status,
        "untracked_files": untracked,
        "file_sets": {
            "branch": branch,
            "staged": staged,
            "unstaged": unstaged,
            "untracked": untracked,
            "in_scope": in_scope,
        },
        "review_commands": commands,
    }


def _shell_quote(value: str) -> str:
    return "'" + value.replace("'", "'\"'\"'") + "'"


TEST_SCRIPTS = ("test:run", "test", "test:unit")
TYPECHECK_SCRIPTS = ("typecheck", "type-check", "check-types", "check:types", "tsc")
LOCKFILE_MANAGERS = (("pnpm-lock.yaml", "pnpm"), ("yarn.lock", "yarn"), ("bun.lockb", "bun"), ("bun.lock", "bun"))
MAX_LISTED_MISSING = 20


def _read_package_json(path: Path) -> dict[str, Any] | None:
    try:
        value = json.loads((path / "package.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    return value if isinstance(value, dict) else None


def _package_manager(path: Path) -> str:
    for lockfile, manager in LOCKFILE_MANAGERS:
        if (path / lockfile).is_file():
            return manager
    return "npm"


def _is_interactive_vitest_script(command_text: str) -> bool:
    try:
        tokens = shlex.split(command_text)
    except ValueError:
        tokens = command_text.split()
    if not tokens or Path(tokens[0]).name != "vitest":
        return False
    return not any(
        arg in ("run", "bench", "typecheck", "list", "--run") or arg.startswith("--watch=false")
        for arg in tokens[1:]
    )


def _first_script(scripts: dict[str, Any], names: Sequence[str], *, skip_interactive_vitest: bool = False) -> str | None:
    for name in names:
        body = scripts.get(name)
        if not isinstance(body, str):
            continue
        if skip_interactive_vitest and _is_interactive_vitest_script(body):
            continue
        return name
    return None


def _uses_mise(path: Path) -> bool:
    """mise picks Node from the checkout's .nvmrc or .node-version, whatever PATH the agent inherited."""
    has_version_file = any((path / name).is_file() for name in (".nvmrc", ".node-version"))
    return has_version_file and shutil.which("mise") is not None


def verification_commands(path: Path, fallback_root: Path | None = None) -> dict[str, Any] | None:
    """Ready test and typecheck commands from package.json and the node_modules that exist on disk."""
    package = _read_package_json(path)
    if package is None:
        return None
    modules = next((root for root in (path, fallback_root) if root and (root / "node_modules").is_dir()), None)
    notes: list[str] = []
    result: dict[str, Any] = {
        "package_manager": _package_manager(path),
        "node_modules": str(modules / "node_modules") if modules else None,
        "test_command": None,
        "typecheck_command": None,
        "missing_dependencies": [],
        "notes": notes,
    }
    if modules is None:
        notes.append(
            "node_modules not found in the target or its source repository: tests and typecheck cannot run. "
            "Report them as not run instead of guessing binary paths."
        )
        return result
    symlinked_from_fallback = (
        modules == path
        and fallback_root is not None
        and (path / "node_modules").is_symlink()
        and (fallback_root / "node_modules").is_dir()
        and (path / "node_modules").resolve() == (fallback_root / "node_modules").resolve()
    )
    if modules != path:
        notes.append(
            f"node_modules resolves only in the source repository {modules}, not in the reviewed checkout: "
            "its packages may not match the reviewed lockfile, and imports may fail to resolve. Report any such failure."
        )
    elif symlinked_from_fallback:
        notes.append(
            f"node_modules in the reviewed checkout is symlinked to the source repository {fallback_root / 'node_modules'}: "
            "its packages may not match the reviewed lockfile. Report any mismatch or resolution failure."
        )
    declared = {
        name
        for section in ("dependencies", "devDependencies")
        if isinstance(package.get(section), dict)
        for name in package[section]
    }
    missing = sorted(name for name in declared if not (modules / "node_modules" / name).is_dir())
    result["missing_dependencies"] = missing
    if missing:
        listed = ", ".join(missing[:MAX_LISTED_MISSING])
        extra = f" and {len(missing) - MAX_LISTED_MISSING} more" if len(missing) > MAX_LISTED_MISSING else ""
        notes.append(
            f"Declared dependencies missing from node_modules: {listed}{extra}. "
            "Behavior that needs them is unverified: report it instead of guessing."
        )

    bin_dir = modules / "node_modules" / ".bin"
    scripts = package.get("scripts") if isinstance(package.get("scripts"), dict) else {}
    prefix = f"cd {_shell_quote(str(path))} && "
    if modules != path:
        prefix += f"PATH={_shell_quote(str(bin_dir))}:\"$PATH\" "
    if _uses_mise(path):
        prefix += "mise exec -- "
    manager = result["package_manager"]

    def command(
        script_names: Sequence[str],
        binary: str,
        binary_args: str,
        required_file: str | None = None,
        *,
        skip_interactive_vitest: bool = False,
    ) -> str | None:
        script = _first_script(scripts, script_names, skip_interactive_vitest=skip_interactive_vitest)
        if script:
            return f"{prefix}{manager} run {script}"
        if (bin_dir / binary).exists() and (required_file is None or (path / required_file).is_file()):
            return f"{prefix}{_shell_quote(str(bin_dir / binary))} {binary_args}".rstrip()
        return None

    runner = "vitest" if (bin_dir / "vitest").exists() else "jest"
    result["test_command"] = command(
        TEST_SCRIPTS,
        runner,
        "run" if runner == "vitest" else "",
        skip_interactive_vitest=True,
    )
    result["typecheck_command"] = command(TYPECHECK_SCRIPTS, "tsc", "--noEmit", "tsconfig.json")
    for label, key in (("test", "test_command"), ("typecheck", "typecheck_command")):
        if result[key] is None:
            notes.append(f"No {label} script or runner found in package.json and node_modules/.bin: report {label} as not run.")
    return result


DEPENDENCY_INSTALL_TIMEOUT = 600
INSTALL_DETAIL_LINES = 20
WORKSPACE_MARKER = ".echat-mr-review-workspace"
STALE_WORKSPACE_MAX_AGE_SECONDS = 24 * 60 * 60


def prune_stale_workspaces(
    output_root: Path,
    *,
    max_age_seconds: float = STALE_WORKSPACE_MAX_AGE_SECONDS,
    now: float | None = None,
) -> list[str]:
    """Remove abandoned review-* workspaces older than max_age_seconds."""
    root = output_root.expanduser()
    if not root.is_dir():
        return []
    current = time.time() if now is None else now
    removed: list[str] = []
    for entry in sorted(root.iterdir()):
        if not entry.is_dir() or entry.is_symlink() or not entry.name.startswith("review-"):
            continue
        marker = entry / WORKSPACE_MARKER
        if not marker.is_file():
            continue
        manifest = entry / "manifest.json"
        probe = manifest if manifest.is_file() else entry
        try:
            age = current - probe.stat().st_mtime
        except OSError:
            continue
        if age < max_age_seconds:
            continue
        try:
            cleanup_workspace(manifest if manifest.is_file() else entry, ignore_errors=True)
            removed.append(str(entry))
        except ReviewError:
            continue
    return removed


def install_review_dependencies(worktree: Path, *, timeout: float) -> dict[str, Any]:
    """Run `npm ci` from the MR's own lockfile inside its isolated worktree; source clones stay untouched."""
    command = ["npm", "ci", "--ignore-scripts", "--prefer-offline", "--no-audit", "--no-fund"]
    nvmrc = worktree / ".nvmrc"
    if _uses_mise(worktree):
        command = ["mise", "exec", "--", *command]
    elif nvmrc.is_file() and shutil.which("n"):
        version = nvmrc.read_text(encoding="utf-8").strip()
        if version:
            command = ["n", "exec", version, *command]
    started = time.monotonic()
    try:
        result = subprocess.run(command, cwd=worktree, text=True, capture_output=True, timeout=timeout, check=False)
        status, output = ("installed" if result.returncode == 0 else "failed"), result.stderr or result.stdout
    except FileNotFoundError:
        status, output = "failed", f"command not found: {command[0]}"
    except subprocess.TimeoutExpired:
        status, output = "failed", f"timed out after {timeout:g}s"
    install: dict[str, Any] = {
        "command": " ".join(command),
        "status": status,
        "seconds": round(time.monotonic() - started, 1),
    }
    if status == "failed":
        install["detail"] = "\n".join(output.strip().splitlines()[-INSTALL_DETAIL_LINES:])
    return install


def _patch_package_name(filename: str) -> str:
    stem = filename[:-6] if filename.endswith(".patch") else filename
    parts = stem.split("+")
    if len(parts) >= 3 and parts[0].startswith("@"):
        return f"{parts[0]}/{parts[1]}"
    return parts[0]


def _detect_skipped_postinstall(worktree: Path) -> dict[str, Any] | None:
    package_json = worktree / "package.json"
    postinstall: str | None = None
    if package_json.is_file():
        try:
            data = json.loads(package_json.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            data = None
        if isinstance(data, dict):
            scripts = data.get("scripts")
            if isinstance(scripts, dict):
                raw_script = scripts.get("postinstall")
                if isinstance(raw_script, str) and raw_script.strip():
                    postinstall = raw_script.strip()
    patches_dir = worktree / "patches"
    patch_files = (
        sorted(item.name for item in patches_dir.iterdir() if item.is_file() and item.name.endswith(".patch"))
        if patches_dir.is_dir()
        else []
    )
    if not postinstall and not patch_files:
        return None
    patched_packages = sorted({_patch_package_name(name) for name in patch_files})
    return {
        "script": postinstall,
        "patches_dir": "patches" if patch_files else None,
        "patch_files": patch_files,
        "patched_packages": patched_packages,
    }


def _link_source_node_modules(worktree: Path, source_repo: Path) -> bool:
    """Symlink source_repo/node_modules into worktree when the worktree has none."""
    worktree_modules = worktree / "node_modules"
    source_modules = source_repo / "node_modules"
    if (
        worktree.resolve() == source_repo.resolve()
        or worktree_modules.exists()
        or worktree_modules.is_symlink()
        or not source_modules.is_dir()
    ):
        return False
    try:
        worktree_modules.symlink_to(source_modules.resolve(), target_is_directory=True)
    except OSError:
        return False
    return True


def mr_verification(
    worktree: Path,
    source_repo: Path,
    *,
    install_dependencies: bool,
    install_timeout: float,
    head_pipeline: dict[str, Any] | None = None,
) -> dict[str, Any] | None:
    verification = verification_commands(worktree, source_repo)
    if verification is None:
        return None
    if _is_green_head_pipeline(head_pipeline):
        if _link_source_node_modules(worktree, source_repo):
            verification = verification_commands(worktree, source_repo) or verification
        verification["install"] = {"status": "skipped", "reason": "green_head_pipeline"}
        sha = head_pipeline.get("sha") if isinstance(head_pipeline, dict) else None
        web_url = head_pipeline.get("web_url") if isinstance(head_pipeline, dict) else None
        details = ", ".join(part for part in (sha, web_url) if part)
        suffix = f" ({details})" if details else ""
        verification["notes"].insert(
            0,
            f"MR CI head_pipeline is already success on this head_sha{suffix}; skipped npm ci in the review worktree. "
            "Local npm checks are not required unless investigating a specific defect or uncovered check.",
        )
        return verification
    if (
        not install_dependencies
        or verification["package_manager"] != "npm"
        or not (worktree / "package-lock.json").is_file()
        or (worktree / "node_modules").exists()
        or (worktree / "node_modules").is_symlink()
    ):
        if _link_source_node_modules(worktree, source_repo):
            verification = verification_commands(worktree, source_repo) or verification
        return verification
    install = install_review_dependencies(worktree, timeout=install_timeout)
    if install["status"] != "installed":
        _link_source_node_modules(worktree, source_repo)
    verification = verification_commands(worktree, source_repo) or verification
    verification["install"] = install
    if install["status"] == "installed":
        verification["notes"].insert(
            0,
            f"Dependencies installed from the MR lockfile into the review worktree ({install['command']}). "
            "Install scripts were skipped: report failures that need native binaries or postinstall output.",
        )
        skipped_postinstall = _detect_skipped_postinstall(worktree)
        if skipped_postinstall:
            verification["skipped_postinstall"] = skipped_postinstall
            script_desc = f'"{skipped_postinstall["script"]}"' if skipped_postinstall["script"] else "postinstall"
            patch_files = skipped_postinstall["patch_files"]
            if patch_files:
                packages = ", ".join(skipped_postinstall["patched_packages"])
                note = (
                    f"Skipped postinstall ({script_desc}) and {len(patch_files)} patch file(s) in patches/ ({packages}): "
                    "unit test failures importing patched vendor packages may be false positives under --ignore-scripts; "
                    "cross-check affected tests against the MR CI pipeline on the same SHA."
                )
            else:
                note = (
                    f"Skipped postinstall ({script_desc}) under --ignore-scripts: "
                    "cross-check any failures that rely on postinstall output against the MR CI pipeline on the same SHA."
                )
            verification["notes"].insert(1, note)
    else:
        verification["notes"].insert(
            0, f"Dependency install in the review worktree failed: {install['detail']}. Commands below use what is left."
        )
    return verification


def task_id_from_commits(repo: Path, head_ref: str, base_ref: str) -> str | None:
    result = git(repo, "log", head_ref, "--not", base_ref, "--format=%B", check=False)
    return extract_task_id(result.stdout) if result.returncode == 0 else None


def resolve_repo_override(items: Sequence[str]) -> dict[str, Path]:
    result: dict[str, Path] = {}
    for item in items:
        if "=" not in item:
            raise ReviewError(f"--repo expects NAME=PATH, got: {item}")
        name, raw_path = item.split("=", 1)
        if not name or not raw_path:
            raise ReviewError(f"--repo expects NAME=PATH, got: {item}")
        result[name] = Path(raw_path).expanduser().resolve()
    return result


def _write_context(workspace: Workspace, context: dict[str, Any]) -> dict[str, str]:
    json_path = workspace.root / "review-context.json"
    markdown_path = workspace.root / "review-context.md"
    _atomic_json(json_path, context)
    markdown_path.write_text(render_context_markdown(context), encoding="utf-8")
    workspace.record_artifacts(json_path, markdown_path)
    return {
        "workspace": str(workspace.root),
        "manifest": str(workspace.manifest_path),
        "review_context_json": str(json_path),
        "review_context_markdown": str(markdown_path),
    }


def prepare_local(
    repos: Sequence[str],
    *,
    workspace_root: Path,
    output_root: Path,
    lock_root: Path,
    base_ref: str | None,
    scope: str,
    related_task_ids: Sequence[str],
    additional_information: str,
    network_timeout: float,
    offline: bool,
) -> dict[str, str]:
    prune_stale_workspaces(output_root)
    workspace = Workspace(output_root, "local", lock_root)
    warnings: list[str] = []
    targets: list[dict[str, Any]] = []
    try:
        for raw_repo in repos:
            candidate = Path(raw_repo).expanduser()
            if not candidate.is_absolute() and not candidate.exists():
                candidate = workspace_root / candidate
            repo = assert_git_repo(candidate)
            source_branch = git_text(repo, "branch", "--show-current") or "DETACHED"
            selected_base = base_ref or preferred_base(repo)
            merge_base_sha = merge_base(repo, "HEAD", selected_base)
            task_id = extract_task_id(source_branch) or task_id_from_commits(repo, "HEAD", selected_base)
            state = repository_state(repo, merge_base_sha, "HEAD", scope)
            targets.append(
                {
                    "kind": "local",
                    "repo": repo.name,
                    "path": str(repo),
                    "source_branch": source_branch,
                    "base_ref": selected_base,
                    "head_ref": "HEAD",
                    "merge_base": merge_base_sha,
                    "scope": scope,
                    "task_id": task_id,
                    "verification": verification_commands(repo),
                    **state,
                }
            )
        context = _build_context(
            workspace, "local", targets, related_task_ids, additional_information, warnings
        )
        return _write_context(workspace, context)
    except Exception:
        cleanup_workspace(workspace.root, ignore_errors=True)
        raise


def prepare_mr(
    urls: Sequence[str],
    *,
    repo_root: Path,
    repo_overrides: dict[str, Path],
    output_root: Path,
    lock_root: Path,
    remote: str,
    fallback_target: str,
    gitlab_token: str | None,
    metadata_file: Path | None,
    related_task_ids: Sequence[str],
    additional_information: str,
    network_timeout: float,
    offline: bool,
    install_dependencies: bool = True,
    install_timeout: float = DEPENDENCY_INSTALL_TIMEOUT,
) -> dict[str, str]:
    refs = [parse_mr_url(url) for url in urls]
    duplicate_keys = [key for key in {ref.key for ref in refs} if sum(item.key == key for item in refs) > 1]
    if duplicate_keys:
        raise ReviewError(f"Duplicate merge request targets: {', '.join(sorted(duplicate_keys))}")
    prune_stale_workspaces(output_root)
    workspace = Workspace(output_root, "mr", lock_root)
    warnings: list[str] = []
    targets: list[dict[str, Any]] = []
    try:
        for ref in refs:
            source_candidate = repo_overrides.get(ref.project_path) or repo_overrides.get(ref.repo) or repo_root / ref.repo
            source_repo = assert_git_repo(source_candidate)
            metadata = load_gitlab_metadata(metadata_file, ref) if metadata_file else None
            if metadata is None:
                metadata, warning = fetch_gitlab_metadata(
                    ref, token=gitlab_token, timeout=network_timeout, offline=offline
                )
                if warning:
                    warnings.append(f"{ref.key}: {warning}; using target {fallback_target}")
            discussions, discussions_warning = fetch_gitlab_discussions(
                ref, token=gitlab_token, timeout=network_timeout, offline=offline
            )
            if discussions_warning:
                warnings.append(f"{ref.key}: {discussions_warning}; MR discussions are not in the context")
            target_branch = str((metadata or {}).get("target_branch") or fallback_target)
            source_branch = str((metadata or {}).get("source_branch") or f"MR !{ref.iid}")
            target_key = hashlib.sha256(ref.key.encode()).hexdigest()[:12]
            ref_prefix = f"refs/echat-mr-review/{workspace.workspace_id}/target-{target_key}"
            head_fetch_ref = f"{ref_prefix}/head"
            base_fetch_ref = f"{ref_prefix}/base"
            worktree = workspace.root / f"{_safe_slug(ref.repo)}--mr-{ref.iid}-{target_key[:6]}"
            with repo_lock(lock_root, source_repo):
                git(
                    source_repo,
                    "fetch",
                    remote,
                    f"+refs/merge-requests/{ref.iid}/head:{head_fetch_ref}",
                    f"+refs/heads/{target_branch}:{base_fetch_ref}",
                    timeout=120,
                )
                git(source_repo, "worktree", "add", "--detach", str(worktree), head_fetch_ref, timeout=60)
                try:
                    workspace.record_worktree(source_repo, worktree, [head_fetch_ref, base_fetch_ref])
                except Exception:
                    git(source_repo, "worktree", "remove", "--force", str(worktree), check=False)
                    git(source_repo, "worktree", "prune", check=False)
                    git(source_repo, "update-ref", "-d", head_fetch_ref, check=False)
                    git(source_repo, "update-ref", "-d", base_fetch_ref, check=False)
                    raise
            merge_base_sha = merge_base(worktree, "HEAD", base_fetch_ref)
            head_sha = git_text(worktree, "rev-parse", "HEAD")
            head_pipeline = compact_head_pipeline((metadata or {}).get("head_pipeline"), head_sha)
            previous_review, history_warning = load_previous_review(ref, worktree, head_sha)
            if history_warning:
                warnings.append(history_warning)
            task_id = (
                extract_task_id(source_branch)
                or extract_task_id(str((metadata or {}).get("title") or ""))
                or extract_task_id(str((metadata or {}).get("description") or ""))
                or task_id_from_commits(worktree, "HEAD", base_fetch_ref)
            )
            state = repository_state(worktree, merge_base_sha, "HEAD", "branch")
            targets.append(
                {
                    "kind": "mr",
                    "repo": ref.repo,
                    "path": str(worktree),
                    "source_repo": str(source_repo),
                    "source_branch": source_branch,
                    "base_ref": base_fetch_ref,
                    "head_ref": "HEAD",
                    "head_sha": head_sha,
                    "merge_base": merge_base_sha,
                    "scope": "branch",
                    "status": state["status"],
                    "untracked_files": state["untracked_files"],
                    "file_sets": state["file_sets"],
                    "review_commands": state["review_commands"],
                    "task_id": task_id,
                    "verification": mr_verification(
                        worktree,
                        source_repo,
                        install_dependencies=install_dependencies,
                        install_timeout=install_timeout,
                        head_pipeline=head_pipeline,
                    ),
                    "mr": {
                        "url": ref.url,
                        "host": ref.host,
                        "project_path": ref.project_path,
                        "iid": ref.iid,
                        "title": (metadata or {}).get("title"),
                        "description": (metadata or {}).get("description"),
                        "source_branch": source_branch,
                        "target_branch": target_branch,
                        "web_url": (metadata or {}).get("web_url") or ref.url,
                        "head_pipeline": head_pipeline,
                        "discussions": discussions,
                    },
                    **({"previous_review": previous_review} if previous_review else {}),
                }
            )
        context = _build_context(workspace, "mr", targets, related_task_ids, additional_information, warnings)
        return _write_context(workspace, context)
    except Exception:
        cleanup_workspace(workspace.root, ignore_errors=True)
        raise


def _build_context(
    workspace: Workspace,
    kind: str,
    targets: list[dict[str, Any]],
    related_task_ids: Sequence[str],
    additional_information: str,
    warnings: list[str],
) -> dict[str, Any]:
    primary_id = targets[0].get("task_id") if targets else None
    related = [{"id": task_id, "task": None} for task_id in extract_task_ids(related_task_ids)]
    return {
        "schema_version": SCHEMA_VERSION,
        "tool": TOOL_NAME,
        "generated_at": utc_now(),
        "kind": kind,
        "workspace": {"id": workspace.workspace_id, "root": str(workspace.root), "manifest": str(workspace.manifest_path)},
        "scope_contract": SCOPE_CONTRACT,
        "targets": targets,
        "primary_task": {"id": primary_id, "task": None},
        "related_tasks": related,
        "additional_information": additional_information,
        "warnings": warnings,
    }


def _task_markdown(task_id: str | None) -> str:
    if not task_id:
        return "- **ID**: не найден\n- **Данные**: ревью выполняется без сверки с задачей."
    return f"- **ID**: {task_id}\n- **Данные**: загрузить через fetch-spacehub-task (MCP)."


def _md_cell(value: Any) -> str:
    return str(value if value not in (None, "") else "—").replace("|", "\\|").replace("\n", " ")


def render_context_markdown(context: dict[str, Any]) -> str:
    targets = context["targets"]
    lines = [
        "# Review context",
        "",
        "## Targets",
        "",
        "| Kind | Repo | Path | MR | Source branch | Base | Head | Merge base | Scope |",
        "|------|------|------|----|---------------|------|------|------------|-------|",
    ]
    for target in targets:
        mr_url = (target.get("mr") or {}).get("url", "—")
        lines.append(
            "| "
            + " | ".join(
                _md_cell(value)
                for value in (
                    target["kind"], target["repo"], f"`{target['path']}`", mr_url,
                    target["source_branch"], target["base_ref"], target["head_ref"],
                    f"`{target['merge_base']}`", target["scope"],
                )
            )
            + " |"
        )
    lines.extend(["", "## Scope contract", "", context["scope_contract"], "", "## Primary task", ""])
    primary = context["primary_task"]
    lines.append(_task_markdown(primary.get("id")))
    if context.get("additional_information"):
        lines.extend(["", "## Additional information", "", context["additional_information"]])
    if context.get("related_tasks"):
        lines.extend(["", "## Related tasks"])
        for related in context["related_tasks"]:
            lines.extend(["", f"### {related['id']}", "", _task_markdown(related["id"])])
    lines.extend(["", "## Repository state"])
    for target in targets:
        lines.extend(
            [
                "",
                f"### {target['repo']}",
                f"- Kind: {target['kind']}",
                f"- Path: `{target['path']}`",
                f"- Branch: `{target['source_branch']}`",
                f"- Scope: {target['scope']}",
                f"- In-scope files: {len(target['file_sets']['in_scope'])}",
            ]
        )
        head_pipeline = (target.get("mr") or {}).get("head_pipeline")
        if isinstance(head_pipeline, dict):
            status = head_pipeline.get("status") or "unknown"
            sha = head_pipeline.get("sha")
            match_text = "matches head_sha" if head_pipeline.get("matches_head") else "differs from head_sha"
            sha_part = f" (`{sha}`, {match_text})" if sha else f" ({match_text})"
            url_part = f", {head_pipeline['web_url']}" if head_pipeline.get("web_url") else ""
            lines.append(f"- Head pipeline: `{status}`{sha_part}{url_part}")
        if target.get("status"):
            lines.extend(["", "```text", target["status"], "```"])
        if target.get("untracked_files"):
            lines.extend(["", "Untracked files:", *[f"- `{item}`" for item in target["untracked_files"]]])
        if target.get("review_commands"):
            lines.extend(["", "Minimal review commands:", "```sh", *target["review_commands"], "```"])
    for target in targets:
        lines.extend(_render_discussions(target))
    lines.extend(_render_previous_reviews(targets))
    for target in targets:
        lines.extend(_render_verification(target))
    if context.get("warnings"):
        lines.extend(["", "## Preparation warnings", "", *[f"- {warning}" for warning in context["warnings"]]])
    return "\n".join(lines) + "\n"


def _render_discussions(target: dict[str, Any]) -> list[str]:
    discussions = (target.get("mr") or {}).get("discussions")
    if discussions is None:
        return []
    lines = ["", f"## MR discussions: {target['repo']}", ""]
    if not discussions:
        return [*lines, "No discussions."]
    for discussion in discussions:
        state = "unresolvable" if not discussion["resolvable"] else ("resolved" if discussion["resolved"] else "unresolved")
        lines.append(f"### Discussion {discussion['id']} ({state})")
        for note in discussion["notes"]:
            position = note.get("position")
            where = f" on `{position['path']}:{position['line']}`" if position else ""
            lines.extend(["", f"**{note['author']}** {note['created_at']}{where}", ""])
            lines.extend(f"> {line}" for line in note["body"].splitlines() or [""])
        lines.append("")
    return lines


def _render_previous_reviews(targets: list[dict[str, Any]]) -> list[str]:
    lines: list[str] = []
    seen_reports: dict[str, str] = {}
    for target in targets:
        previous = target.get("previous_review")
        if not previous:
            continue
        report_text = str(previous.get("report") or "")
        duplicate_of = seen_reports.get(report_text)
        if duplicate_of is None:
            seen_reports[report_text] = str(target["repo"])
        lines.extend(_render_previous_review(target, duplicate_of=duplicate_of))
    return lines


def _render_previous_review(target: dict[str, Any], *, duplicate_of: str | None = None) -> list[str]:
    previous = target.get("previous_review")
    if not previous:
        return []
    lines = [
        "",
        f"## Previous review: {target['repo']}",
        "",
        f"- Reviewed at: {previous['reviewed_at']}",
        f"- Previous head: `{previous['head_sha']}`",
        f"- Current head: `{target['head_sha']}`",
        f"- Same head: {'yes' if previous['same_head'] else 'no'}",
        f"- Previous head reachable in the worktree: {'yes' if previous['head_reachable'] else 'no'}",
        f"- Record: `{previous['path']}`",
    ]
    if previous["head_reachable"] and not previous["same_head"]:
        command = f"git -C {_shell_quote(target['path'])} diff --find-renames {previous['head_sha']}..HEAD --"
        lines.extend(["", "Incremental diff since the previous review:", "```sh", command, "```"])
    elif not previous["same_head"]:
        lines.extend(["", "The previous head is not in the worktree: review the whole scope and check each previous finding against it."])
    if duplicate_of is not None:
        lines.extend(["", f"- Previous report: identical to `{duplicate_of}` above."])
    else:
        lines.extend(["", "Previous report:", ""])
        lines.extend(f"> {line}" for line in previous["report"].splitlines() or [""])
    return lines


def _render_verification(target: dict[str, Any]) -> list[str]:
    verification = target.get("verification")
    if not verification:
        return []
    lines = ["", f"## Verification commands: {target['repo']}", ""]
    commands = [verification[key] for key in ("test_command", "typecheck_command") if verification.get(key)]
    if commands:
        lines.extend(["```sh", *commands, "```", ""])
    lines.extend(f"- {note}" for note in verification["notes"])
    return lines


def _is_within(path: Path, parent: Path) -> bool:
    try:
        path.resolve().relative_to(parent.resolve())
        return True
    except ValueError:
        return False


def _validated_manifest(path: Path) -> tuple[dict[str, Any], Path]:
    supplied = path.expanduser().resolve()
    manifest_path = supplied if supplied.name == "manifest.json" else supplied / "manifest.json"
    manifest = _load_json(manifest_path)
    if not isinstance(manifest, dict) or manifest.get("tool") != TOOL_NAME or manifest.get("schema_version") != SCHEMA_VERSION:
        raise ReviewError(f"Not a {TOOL_NAME} manifest: {manifest_path}")
    root = Path(str(manifest.get("root", ""))).resolve()
    if manifest_path.parent != root:
        raise ReviewError(f"Manifest root mismatch: {manifest_path}")
    marker = root / ".echat-mr-review-workspace"
    try:
        marker_id = marker.read_text(encoding="utf-8").strip()
    except OSError as error:
        raise ReviewError(f"Missing workspace ownership marker: {marker}") from error
    if marker_id != manifest.get("workspace_id") or root == Path(root.anchor) or len(root.parts) < 3:
        raise ReviewError(f"Unsafe workspace ownership data: {root}")
    return manifest, root


def cleanup_workspace(path: Path, *, dry_run: bool = False, ignore_errors: bool = False) -> dict[str, Any]:
    manifest, root = _validated_manifest(path)
    plan = {"workspace": str(root), "worktrees": [item.get("path") for item in manifest.get("worktrees", [])]}
    if dry_run:
        return plan
    try:
        cwd = Path.cwd()
    except OSError:
        cwd = None
    # The calling shell would be left in a deleted directory and fail its next command.
    if not ignore_errors and cwd is not None and _is_within(cwd, root):
        raise ReviewError(
            f"The current directory {cwd} is inside the workspace {root}; "
            "run cleanup from another directory, for example after cd ~"
        )
    warnings: list[str] = []
    lock_root = Path(str(manifest.get("lock_root"))).expanduser().resolve()
    for item in reversed(manifest.get("worktrees", [])):
        try:
            source_repo = Path(item["source_repo"]).resolve()
            worktree = Path(item["path"]).resolve()
            if not _is_within(worktree, root):
                raise ReviewError(f"Refusing to remove worktree outside workspace: {worktree}")
            expected_prefix = f"refs/echat-mr-review/{manifest['workspace_id']}/"
            refs = [str(ref) for ref in item.get("refs", [])]
            if any(not ref.startswith(expected_prefix) for ref in refs):
                raise ReviewError(f"Refusing to delete unowned Git ref in manifest for {worktree}")
            node_modules = worktree / "node_modules"
            if node_modules.is_symlink():
                node_modules.unlink(missing_ok=True)
            if source_repo.exists():
                with repo_lock(lock_root, source_repo):
                    result = git(source_repo, "worktree", "remove", "--force", str(worktree), timeout=60, check=False)
                    if result.returncode != 0 and worktree.exists():
                        shutil.rmtree(worktree)
                    git(source_repo, "worktree", "prune", check=False)
                    for ref in refs:
                        git(source_repo, "update-ref", "-d", ref, check=False)
            elif worktree.exists():
                shutil.rmtree(worktree)
                warnings.append(f"Source repository missing; removed files but could not prune Git metadata: {source_repo}")
        except Exception as error:
            if not ignore_errors:
                raise
            warnings.append(str(error))
    try:
        shutil.rmtree(root)
    except OSError:
        if not ignore_errors:
            raise
    return {**plan, "warnings": warnings}
