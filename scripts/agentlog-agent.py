#!/usr/bin/env python3
"""Official AgentLog entrypoint for AI agents that do not write session files.

Run the commands in docs/AGENT_SETUP.md. Do not reimplement the HTTP calls.
This process never prints an admin password, pairing code, session cookie,
or collector token.

Commands:
  pair        Register this collector (--code, or AGENTLOG_ADMIN_PASSWORD).
  ingest      POST agentlog.v2 JSON/JSONL, or one activity via convenience flags.
  heartbeat   Send one heartbeat, or loop every 90s under a pid-file lock.
  verify      Check collector status, today's journal, and project buckets.
"""

from __future__ import annotations

import argparse
import datetime
import json
import os
import platform
import re
import signal
import socket
import stat
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from zoneinfo import ZoneInfo

SCHEMA = "agentlog.v2"
VERSION = "0.1.0"
USER_AGENT = f"agentlog-agent/{VERSION}"
DEFAULT_HEARTBEAT_INTERVAL = 90
DELAYED_THRESHOLD_SEC = 120
MIN_HEARTBEAT_INTERVAL = 15
MAX_INPUT_BYTES = 8 << 20
OUTCOMES = frozenset({"completed", "failed", "incomplete"})
REDACTED = "[REDACTED]"

# Kept open for the life of a heartbeat loop so the lock is not released early.
_LOCK_FDS: list[int] = []

DROP_KEYS = frozenset({
    "system_prompt",
    "system_message",
    "raw_prompt",
    "raw_transcript",
    "raw_system",
    "messages",
    "conversation",
    "prompt",
})
TEXT_KEYS = frozenset({
    "title",
    "snippet",
    "first_request",
    "last_reply_tail",
    "project",
    "last_error",
    "details",
    "rule_summary",
    "llm_summary",
    "llm_notes",
})
TEXT_LIMITS = {
    "title": 200,
    "snippet": 200,
    "first_request": 300,
    "last_reply_tail": 500,
    "project": 120,
}
SYSTEM_PREFIXES = (
    "you are ",
    "you're ",
    "system:",
    "system prompt:",
    "<system>",
    "<<sys>>",
)
SYSTEM_FENCE = re.compile(r"(?is)<system>.*?</system>|</?system>|```(?:system|prompt).*?```")
_REDACT_RULES: list[tuple[re.Pattern[str], str]] = [
    (re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)"), REDACTED),
    (re.compile(r"\beyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}"), REDACTED),
    (re.compile(r"\beyJ[A-Za-z0-9_\-+/=]{16,}"), REDACTED),
    (re.compile(r"\bsk-[A-Za-z0-9][A-Za-z0-9_\-]{15,}"), REDACTED),
    (re.compile(r"\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}"), REDACTED),
    (re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}"), REDACTED),
    (re.compile(r"\bAIza[0-9A-Za-z_\-]{30,}"), REDACTED),
    (re.compile(r"\bxox[abposr]-[A-Za-z0-9\-]{8,}"), REDACTED),
    (re.compile(r"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b"), REDACTED),
    (re.compile(r"(?i)\b(bearer)\s+[A-Za-z0-9._~+/\-]{8,}=*"), r"\1 " + REDACTED),
    (re.compile(r"([a-zA-Z][a-zA-Z0-9+.\-]*://[^/\s:@]+):[^/\s@]+@"), r"\1:" + REDACTED + "@"),
    (re.compile(r"\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b"), REDACTED),
    (re.compile(r"(?<!\w)\+\d{1,3}(?:[\s.-]\d{2,4}){2,4}(?!\w)"), REDACTED),
    (re.compile(
        r"(?i)\b(password|passwd|pwd|passphrase|secret|client[_-]?secret|token|"
        r"access[_-]?token|refresh[_-]?token|auth[_-]?token|api[_-]?key|apikey|"
        r"access[_-]?key|private[_-]?key)([\"']?\s*[=:]\s*)(\"[^\"]*\"|'[^']*'|[^\s\"'&,;]+)"
    ), r"\1\2" + REDACTED),
]
_HOME_POSIX = re.compile(r"(?:/home|/Users)/[^/\s\"'<>:]+")
_HOME_WIN = re.compile(r"(?i)[a-z]:\\Users\\[^\\\s\"'<>:]+")
_SPACE = re.compile(r"\s+")


class AgentError(Exception):
    """A failed AgentLog operation."""


class UsageError(AgentError):
    """The command line or payload is not usable."""


class Scrubber:
    """Masks configured secret values and known token shapes in process output."""

    def __init__(self) -> None:
        self._secrets: list[str] = []

    def add(self, value: object, min_len: int = 8) -> None:
        if not isinstance(value, str):
            return
        value = value.strip()
        if len(value) < min_len or value in self._secrets:
            return
        self._secrets.append(value)
        self._secrets.sort(key=len, reverse=True)

    def __call__(self, text: str) -> str:
        text = redact(text)
        for secret in self._secrets:
            text = text.replace(secret, REDACTED)
        return text


def redact(value: str) -> str:
    """Mask API keys, tokens, bearer credentials, passwords, emails, and phone numbers."""
    for pattern, repl in _REDACT_RULES:
        value = pattern.sub(repl, value)
    return value


def scrub_text(value: str) -> str:
    """Redact a free-text field and drop a pasted system prompt."""
    value = SYSTEM_FENCE.sub(" ", value)
    stripped = value.strip()
    if len(stripped) >= 80 and stripped.lower().startswith(SYSTEM_PREFIXES):
        return ""
    value = redact(stripped)
    home = os.path.expanduser("~")
    if home and home not in ("/", "~") and home in value:
        value = value.replace(home, "~")
    value = _HOME_POSIX.sub("~", value)
    value = _HOME_WIN.sub("~", value)
    return _SPACE.sub(" ", value).strip()


def scrub_obj(obj: object) -> object:
    """Return a copy of an ingest document with secrets and system prompts removed."""
    if isinstance(obj, dict):
        out: dict[str, object] = {}
        for key, value in obj.items():
            lowered = str(key).lower()
            if lowered in DROP_KEYS:
                continue
            if lowered in TEXT_KEYS and isinstance(value, str):
                cleaned = scrub_text(value)
                limit = TEXT_LIMITS.get(lowered)
                if limit is not None:
                    cleaned = cleaned[:limit]
                if cleaned:
                    out[key] = cleaned
                continue
            if lowered in TEXT_KEYS and isinstance(value, list):
                items = []
                for item in value:
                    if isinstance(item, str):
                        cleaned = scrub_text(item)
                        if cleaned:
                            items.append(cleaned[: TEXT_LIMITS.get(lowered, 200)])
                    else:
                        items.append(scrub_obj(item))
                if items:
                    out[key] = items
                continue
            out[key] = scrub_obj(value)
        return out
    if isinstance(obj, list):
        return [scrub_obj(item) for item in obj]
    if isinstance(obj, str):
        return redact(obj)
    return obj


def is_private_host(host: str) -> bool:
    """Report whether host is loopback, RFC1918, link-local, or CGNAT (Tailscale)."""
    import ipaddress

    host = host.strip("[]").lower()
    if host == "localhost" or host.endswith(".localhost"):
        return True
    try:
        addr = ipaddress.ip_address(host)
    except ValueError:
        return False
    if addr.version == 4 and addr in ipaddress.ip_network("100.64.0.0/10"):
        return True
    return bool(addr.is_private or addr.is_loopback or addr.is_link_local)


def validate_server_url(raw: str, allow_insecure: bool) -> str:
    """Return a normalized server origin, or raise UsageError."""
    raw = raw.strip()
    parsed = urllib.parse.urlsplit(raw)
    if parsed.username or parsed.password:
        raise UsageError("server url must not contain credentials")
    if parsed.query or parsed.fragment:
        raise UsageError("server url must not contain a query or fragment")
    host = parsed.hostname or ""
    if parsed.scheme not in ("https", "http") or not host or not parsed.netloc:
        raise UsageError("server url must be http(s) with a host")
    if parsed.scheme == "http" and not allow_insecure and not is_private_host(host):
        raise UsageError(
            f"refusing plain http to non-private host {host!r} (use https or --allow-insecure)"
        )
    return f"{parsed.scheme}://{parsed.netloc}{parsed.path.rstrip('/')}"


def normalize_os() -> str:
    name = platform.system().lower()
    return {"linux": "linux", "darwin": "darwin", "windows": "windows"}.get(name, name or "unknown")


def normalize_arch() -> str:
    machine = platform.machine().lower()
    return {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(
        machine, machine or "unknown"
    )


def machine_hostname(override: str = "") -> str:
    name = (override or "").strip() or socket.gethostname().strip() or "agentlog-agent"
    return name[:255]


def default_config_path() -> str:
    base = os.environ.get("XDG_CONFIG_HOME") or os.path.join(os.path.expanduser("~"), ".config")
    return os.path.join(base, "agentlog", "config.json")


def default_pid_path() -> str:
    base = os.environ.get("XDG_STATE_HOME") or os.path.join(os.path.expanduser("~"), ".local", "state")
    return os.path.join(base, "agentlog", "heartbeat.pid")


def load_config(path: str, scrub: Scrubber) -> dict:
    path = path or default_config_path()
    cfg: dict = {"_path": path}
    if not os.path.exists(path):
        return cfg
    with open(path, encoding="utf-8") as handle:
        raw = handle.read()
    if raw.strip():
        try:
            data = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise AgentError(f"config is not valid JSON (line {exc.lineno})") from exc
        if not isinstance(data, dict):
            raise AgentError("config must be a JSON object")
        cfg.update(data)
        cfg["_path"] = path
    scrub.add(str(cfg.get("token") or ""))
    try:
        mode = os.stat(path).st_mode & 0o777
        if mode & 0o077:
            os.chmod(path, 0o600)
    except OSError:
        pass
    return cfg


def save_config(cfg: dict) -> None:
    path = cfg["_path"]
    parent = os.path.dirname(path) or "."
    created = not os.path.isdir(parent)
    os.makedirs(parent, mode=0o700, exist_ok=True)
    if created:
        os.chmod(parent, 0o700)
    payload = {key: value for key, value in cfg.items() if key != "_path"}
    data = json.dumps(payload, indent=2, ensure_ascii=False).encode("utf-8") + b"\n"
    fd, tmp = tempfile.mkstemp(prefix=".config-", suffix=".json", dir=parent)
    try:
        os.fchmod(fd, 0o600)
        os.write(fd, data)
        os.close(fd)
        fd = -1
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
        os.chmod(path, 0o600)
    finally:
        if fd >= 0:
            os.close(fd)
        if tmp and os.path.exists(tmp):
            try:
                os.remove(tmp)
            except OSError:
                pass
    mode = os.stat(path).st_mode
    if stat.S_IMODE(mode) & 0o077:
        raise AgentError("config file is readable by group or others; expected mode 0600")


def resolve_server(args: argparse.Namespace, cfg: dict) -> str:
    raw = (getattr(args, "server", "") or "").strip()
    if not raw:
        raw = str(cfg.get("server_url") or "").strip()
    if not raw:
        raw = os.environ.get("AGENTLOG_SERVER", "").strip()
    if not raw:
        raise UsageError("pass --server or set AGENTLOG_SERVER")
    allow = bool(getattr(args, "allow_insecure", False) or cfg.get("allow_insecure"))
    return validate_server_url(raw, allow)


def allow_insecure(args: argparse.Namespace, cfg: dict) -> bool:
    return bool(getattr(args, "allow_insecure", False) or cfg.get("allow_insecure"))


class Client:
    """Direct HTTP client. Env proxies are ignored so a LAN server is reached as given."""

    def __init__(self, base_url: str, scrub: Scrubber) -> None:
        self.base_url = base_url.rstrip("/")
        self.scrub = scrub
        self.cookies: dict[str, str] = {}
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect())

    def get_json(self, path: str, bearer: str = "") -> dict:
        return self._json("GET", path, None, bearer)

    def post_json(self, path: str, body: object, bearer: str = "") -> dict:
        return self._json("POST", path, body, bearer)

    def _json(self, method: str, path: str, body: object, bearer: str) -> dict:
        data = None
        headers = {"Accept": "application/json", "User-Agent": USER_AGENT}
        if body is not None:
            data = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
            headers["Content-Type"] = "application/json; charset=utf-8"
        if bearer:
            headers["Authorization"] = "Bearer " + bearer
        if self.cookies:
            headers["Cookie"] = "; ".join(f"{key}={value}" for key, value in self.cookies.items())
        request = urllib.request.Request(self.base_url + path, data=data, headers=headers, method=method)
        try:
            with self.opener.open(request, timeout=30) as response:
                status = getattr(response, "status", 200)
                payload = response.read()
                header_map = response.headers
        except urllib.error.HTTPError as exc:
            status = exc.code
            payload = exc.read()
            header_map = exc.headers
        except urllib.error.URLError as exc:
            reason = exc.reason if isinstance(exc.reason, str) else str(exc.reason)
            raise AgentError(self.scrub(f"request {method} {path} failed: {reason}")) from exc
        self._absorb_cookies(header_map)
        text = payload.decode("utf-8", "replace")
        if status < 200 or status > 299:
            detail = self.scrub(text.strip())[:300]
            raise AgentError(f"HTTP {status} {path}" + (f": {detail}" if detail else ""))
        if not text.strip():
            return {}
        try:
            parsed = json.loads(text)
        except json.JSONDecodeError as exc:
            raise AgentError(f"response from {path} was not JSON") from exc
        if not isinstance(parsed, dict):
            raise AgentError(f"response from {path} was not a JSON object")
        return parsed

    def _absorb_cookies(self, headers: object) -> None:
        values: list[str] = []
        if headers is not None and hasattr(headers, "get_all"):
            values.extend(headers.get_all("Set-Cookie") or [])
        elif headers is not None:
            single = headers.get("Set-Cookie") if hasattr(headers, "get") else None
            if single:
                values.append(single)
        for raw in values:
            first = raw.split(";", 1)[0]
            if "=" not in first:
                continue
            name, value = first.split("=", 1)
            value = value.strip()
            if name.strip():
                self.cookies[name.strip()] = value
            self.scrub.add(value)


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # noqa: ANN001
        raise AgentError(f"unexpected redirect ({code})")


def emit(scrub: Scrubber, message: str, err: bool = False) -> None:
    print(scrub(message), file=sys.stderr if err else sys.stdout)


def open_admin(client: Client, scrub: Scrubber) -> None:
    """GET /api/v1/auth/status, then POST /api/v1/auth/login when password mode requires it."""
    status = client.get_json("/api/v1/auth/status")
    mode = str(status.get("mode") or "")
    if status.get("authenticated") or mode == "none":
        return
    if mode != "password":
        raise AgentError(f"unsupported auth mode {mode!r}; expected password or none")
    password = os.environ.get("AGENTLOG_ADMIN_PASSWORD", "")
    scrub.add(password)
    if not password:
        raise UsageError("set AGENTLOG_ADMIN_PASSWORD, or pass --code when pairing")
    client.post_json("/api/v1/auth/login", {"password": password})


def register_collector(client: Client, scrub: Scrubber, code: str, hostname: str) -> dict:
    scrub.add(code, min_len=6)
    response = client.post_json(
        "/api/v1/pairing/register",
        {
            "code": code,
            "hostname": hostname,
            "os": normalize_os(),
            "arch": normalize_arch(),
            "collector_version": USER_AGENT[:64],
        },
    )
    token = str(response.get("token") or "")
    collector_id = str(response.get("collector_id") or "")
    scrub.add(token)
    if not token or not collector_id:
        raise AgentError("pairing response missing collector_id or token")
    return response


def same_name(collectors: object, name: str) -> list[dict]:
    want = name.strip().casefold()
    found = []
    if not isinstance(collectors, list):
        return found
    for item in collectors:
        if not isinstance(item, dict) or item.get("revoked"):
            continue
        if str(item.get("name") or "").strip().casefold() == want:
            found.append(item)
    return found


def cmd_pair(args: argparse.Namespace, scrub: Scrubber) -> int:
    cfg = load_config(args.config, scrub)
    server = resolve_server(args, cfg)
    hostname = machine_hostname(args.hostname)
    name = (args.name or "").strip() or hostname
    code = (args.code or "").strip()
    if code:
        scrub.add(code, min_len=6)
        if not re.fullmatch(r"\d{6}", code):
            raise UsageError("pairing code must be six digits")
        client = Client(server, scrub)
        response = register_collector(client, scrub, code, hostname)
    else:
        client = Client(server, scrub)
        # Status, then login when required. The issued code stays in memory.
        open_admin(client, scrub)
        listed = client.get_json("/api/v1/collectors")
        if not args.force:
            matches = same_name(listed.get("collectors"), name)
            local_id = str(cfg.get("collector_id") or "")
            local_token = str(cfg.get("token") or "")
            if matches:
                chosen = next((item for item in matches if item.get("id") == local_id), None)
                if chosen is not None and local_token:
                    emit(
                        scrub,
                        f"already paired collector_id={chosen.get('id')} status={chosen.get('status') or 'unknown'}",
                    )
                    return 0
                raise AgentError(
                    f"collector {name} already exists; pass --force to register another, "
                    "or restore the config.json that holds its token"
                )
        created = client.post_json(
            "/api/v1/pairing/codes",
            {"name": name[:255], "auto_approve": True},
        )
        issued = str(created.get("code") or "")
        scrub.add(issued, min_len=6)
        if not re.fullmatch(r"\d{6}", issued):
            raise AgentError("pairing code response was not a six-digit code")
        response = register_collector(client, scrub, issued, hostname)
    token = str(response.get("token") or "")
    collector_id = str(response.get("collector_id") or "")
    cfg["server_url"] = server
    cfg["collector_id"] = collector_id
    cfg["token"] = token
    cfg["collector_name"] = name[:255]
    if allow_insecure(args, cfg):
        cfg["allow_insecure"] = True
    else:
        cfg.pop("allow_insecure", None)
    save_config(cfg)
    status = response.get("status") or ("online" if response.get("approved") else "pending")
    emit(scrub, f"paired collector_id={collector_id} status={status}")
    emit(scrub, "config_mode=0600")
    return 0


def _coerce_epoch(value: object, label: str) -> int:
    if isinstance(value, bool) or value is None:
        raise UsageError(f"{label} must be a positive UTC epoch second")
    if isinstance(value, float):
        if not value.is_integer():
            raise UsageError(f"{label} must be whole UTC epoch seconds")
        value = int(value)
    if isinstance(value, str) and value.isdigit():
        value = int(value)
    if not isinstance(value, int) or value <= 0:
        raise UsageError(f"{label} must be a positive UTC epoch second")
    return value


def normalize_outcome_fields(session: dict) -> None:
    raw = session.get("outcome")
    if not isinstance(raw, str) or not raw.strip():
        session.pop("outcome", None)
        return
    lowered = raw.strip().lower()
    if lowered in OUTCOMES:
        session["outcome"] = lowered
        return
    evidence = session.get("evidence")
    if not isinstance(evidence, dict):
        evidence = {}
        session["evidence"] = evidence
    evidence.setdefault("last_reply_tail", raw)
    session.pop("outcome", None)


def classify_record(obj: object) -> str:
    if not isinstance(obj, dict):
        raise UsageError("ingest records must be JSON objects")
    # A session or event may itself carry schema=agentlog.v2. Only a wrapper
    # with sessions, events, or heartbeat is a full ingest document.
    if any(key in obj for key in ("sessions", "events", "heartbeat")):
        return "ingest"
    if "source_event_id" in obj:
        return "event"
    if "thread_id" in obj:
        return "session"
    if obj.get("schema") == SCHEMA:
        return "ingest"
    raise UsageError("unrecognized ingest record (want agentlog.v2, a session, or an event)")


def _finalize_request(req: dict) -> dict:
    if not isinstance(req, dict):
        raise UsageError("ingest document must be a JSON object")
    raw_sessions = req.get("sessions") or []
    if isinstance(raw_sessions, list):
        for session in raw_sessions:
            if isinstance(session, dict):
                normalize_outcome_fields(session)
    req = scrub_obj(req)
    if not isinstance(req, dict):
        raise UsageError("ingest document must be a JSON object")
    if not req.get("schema"):
        req["schema"] = SCHEMA
    if req.get("schema") != SCHEMA:
        raise UsageError(f"unsupported schema {req.get('schema')}")
    sessions = req.get("sessions") or []
    events = req.get("events") or []
    if not isinstance(sessions, list) or not isinstance(events, list):
        raise UsageError("sessions and events must be arrays")
    if not sessions and not events and not req.get("heartbeat"):
        raise UsageError("ingest payload is empty")
    for index, session in enumerate(sessions):
        if not isinstance(session, dict):
            raise UsageError(f"sessions[{index}] must be an object")
        if not str(session.get("agent") or "").strip() or not str(session.get("thread_id") or "").strip():
            raise UsageError(f"sessions[{index}] requires agent and thread_id")
        if "source_seq" not in session:
            session["source_seq"] = 0
        session.setdefault("parser_version", USER_AGENT)
        session.setdefault("schema", SCHEMA)
        if isinstance(session.get("evidence"), dict) and not session["evidence"]:
            session.pop("evidence", None)
    for index, event in enumerate(events):
        if not isinstance(event, dict):
            raise UsageError(f"events[{index}] must be an object")
        if not all(str(event.get(key) or "").strip() for key in ("agent", "thread_id", "source_event_id")):
            raise UsageError(f"events[{index}] requires agent, thread_id, and source_event_id")
        event["event_ts"] = _coerce_epoch(event.get("event_ts"), f"events[{index}].event_ts")
        event.setdefault("parser_version", USER_AGENT)
    req["sessions"] = sessions
    req["events"] = events
    return req


def parse_ingest_text(text: str) -> list[dict]:
    text = text.lstrip("\ufeff").strip()
    if not text:
        raise UsageError("ingest input is empty")
    try:
        data: object = json.loads(text)
    except json.JSONDecodeError:
        records = []
        for lineno, line in enumerate(text.splitlines(), 1):
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise UsageError(f"ingest line {lineno} is not JSON") from exc
        data = records
    items = data if isinstance(data, list) else [data]
    ingests: list[dict] = []
    sessions: list[dict] = []
    events: list[dict] = []
    for item in items:
        kind = classify_record(item)
        if kind == "ingest":
            ingests.append(item)
        elif kind == "session":
            sessions.append(item)
        else:
            events.append(item)
    if ingests and (sessions or events):
        raise UsageError("do not mix full ingest documents with bare session or event lines")
    if not ingests:
        ingests = [{"schema": SCHEMA, "sessions": sessions, "events": events}]
    return [_finalize_request(req) for req in ingests]


def convenience_request(args: argparse.Namespace) -> dict:
    missing = [
        flag
        for flag, value in (
            ("--agent", args.agent),
            ("--project", args.project),
            ("--title", args.title),
            ("--outcome", args.outcome),
        )
        if not (value or "").strip()
    ]
    if missing:
        raise UsageError("convenience ingest requires " + ", ".join(missing))
    now = int(time.time())
    thread = (args.thread or "").strip() or ("agentlog-" + uuid.uuid4().hex)
    event_id = (args.event_id or "").strip() or uuid.uuid4().hex
    outcome = args.outcome.strip()
    session: dict = {
        "schema": SCHEMA,
        "agent": args.agent.strip(),
        "thread_id": thread,
        "source_seq": 1,
        "project": args.project.strip(),
        "title": args.title,
        "started_at": now,
        "last_activity_at": now,
        "parser_version": USER_AGENT,
        "evidence": {},
    }
    event: dict = {
        "agent": args.agent.strip(),
        "thread_id": thread,
        "source_event_id": event_id,
        "event_ts": now,
        "parser_version": USER_AGENT,
        "tokens": {"input": 0, "output": 0, "cache_read": 0, "cache_write": 0, "reasoning": 0},
    }
    if (args.model or "").strip():
        event["model"] = args.model.strip()
    if outcome.lower() in OUTCOMES:
        session["outcome"] = outcome.lower()
    else:
        session["evidence"]["last_reply_tail"] = outcome
        event["snippet"] = outcome
    title = args.title.strip()
    if len(title) >= 80 and title.lower().startswith(SYSTEM_PREFIXES):
        raise UsageError("title looks like a system prompt; send a short activity title")
    prepared = _finalize_request({"schema": SCHEMA, "sessions": [session], "events": [event]})
    if not prepared["sessions"] or not prepared["sessions"][0].get("title"):
        raise UsageError("title looks like a system prompt or was empty after redaction")
    if not prepared["sessions"][0].get("project"):
        raise UsageError("project was empty after redaction")
    return prepared


def read_limited(text: str) -> str:
    if len(text.encode("utf-8")) > MAX_INPUT_BYTES:
        raise UsageError("ingest input exceeds 8 MiB")
    return text


def post_ingests(client: Client, token: str, requests: list[dict], scrub: Scrubber) -> int:
    sessions = 0
    events = 0
    for req in requests:
        response = client.post_json("/api/v1/ingest", req, bearer=token)
        if response.get("ok") is False:
            raise AgentError("server did not acknowledge ingest")
        sessions += int(response.get("accepted_sessions") or 0)
        events += int(response.get("accepted_events") or 0)
    emit(scrub, f"ingest ok sessions={sessions} events={events}")
    return 0


def cmd_ingest(args: argparse.Namespace, scrub: Scrubber) -> int:
    convenience = any((args.agent, args.project, args.title, args.outcome, args.thread, args.model))
    if args.input and convenience:
        raise UsageError("pass either --input or convenience flags, not both")
    cfg = load_config(args.config, scrub)
    if not cfg.get("server_url") or not cfg.get("token"):
        raise AgentError("collector is not paired; run pair before ingest")
    if convenience:
        requests = [convenience_request(args)]
    else:
        if args.input and args.input != "-":
            try:
                with open(args.input, encoding="utf-8-sig") as handle:
                    text = read_limited(handle.read(MAX_INPUT_BYTES + 1))
            except OSError as exc:
                raise AgentError(f"cannot read ingest input: {exc.strerror or exc}") from exc
        elif args.input == "-" or not sys.stdin.isatty():
            text = read_limited(sys.stdin.read(MAX_INPUT_BYTES + 1))
        else:
            raise UsageError("pass --input or --agent/--project/--title/--outcome")
        requests = parse_ingest_text(text)
    server = resolve_server(args, cfg)
    client = Client(server, scrub)
    return post_ingests(client, str(cfg.get("token") or ""), requests, scrub)


def heartbeat_body(hostname: str) -> dict:
    return {
        "schema": SCHEMA,
        "heartbeat": {
            "collector_version": USER_AGENT,
            "hostname": hostname,
            "os": normalize_os(),
            "arch": normalize_arch(),
            "outbox_pending": 0,
            "paused": False,
            "runtimes": {
                "grokbot": {
                    "installed": True,
                    "session_count": 0,
                    "parse_errors": 0,
                    "mode": "push",
                }
            },
        },
    }


def send_heartbeat(args: argparse.Namespace, cfg: dict, scrub: Scrubber) -> None:
    if not cfg.get("server_url") or not cfg.get("token"):
        raise AgentError("collector is not paired; run pair before heartbeat")
    server = resolve_server(args, cfg)
    client = Client(server, scrub)
    response = client.post_json(
        "/api/v1/ingest",
        heartbeat_body(machine_hostname(getattr(args, "hostname", "") or "")),
        bearer=str(cfg.get("token") or ""),
    )
    if response.get("ok") is False:
        raise AgentError("server did not acknowledge heartbeat")


def check_interval(interval: int, allow_slow: bool) -> None:
    if interval < MIN_HEARTBEAT_INTERVAL:
        raise UsageError(f"--interval must be at least {MIN_HEARTBEAT_INTERVAL} seconds")
    if interval >= DELAYED_THRESHOLD_SEC and not allow_slow:
        raise UsageError(
            f"--interval must stay below the {DELAYED_THRESHOLD_SEC}s delayed threshold "
            "(default is 90); pass --allow-slow-interval only if the server threshold is higher"
        )


def _read_pid(fd: int) -> str:
    try:
        os.lseek(fd, 0, os.SEEK_SET)
        return os.read(fd, 64).decode("utf-8", "replace").strip().split()[0]
    except (OSError, IndexError):
        return ""


def acquire_heartbeat_lock(path: str) -> str | None:
    """Take the heartbeat lock. Return the existing pid when another loop holds it."""
    import fcntl

    parent = os.path.dirname(path) or "."
    os.makedirs(parent, mode=0o700, exist_ok=True)
    fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o644)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        pid = _read_pid(fd)
        os.close(fd)
        return pid or "unknown"
    os.ftruncate(fd, 0)
    os.write(fd, f"{os.getpid()}\n".encode())
    _LOCK_FDS.append(fd)
    return None


def cmd_heartbeat(args: argparse.Namespace, scrub: Scrubber) -> int:
    cfg = load_config(args.config, scrub)
    if not args.loop:
        if args.interval is not None:
            raise UsageError("--interval requires --loop")
        send_heartbeat(args, cfg, scrub)
        emit(scrub, "heartbeat ok")
        return 0
    interval = DEFAULT_HEARTBEAT_INTERVAL if args.interval is None else args.interval
    check_interval(interval, args.allow_slow_interval)
    pid_path = args.pid_file or default_pid_path()
    existing = acquire_heartbeat_lock(pid_path)
    if existing is not None:
        emit(scrub, f"heartbeat already running pid={existing}")
        return 0

    def _stop(signum, frame):  # noqa: ANN001
        raise SystemExit(0)

    signal.signal(signal.SIGTERM, _stop)
    signal.signal(signal.SIGINT, _stop)
    while True:
        send_heartbeat(args, cfg, scrub)
        emit(scrub, "heartbeat ok")
        time.sleep(interval)


def date_in_zone(zone_name: str, now: datetime.datetime | None = None) -> str:
    """Calendar date in an IANA timezone. `now` defaults to the current UTC instant."""
    if now is None:
        now = datetime.datetime.now(datetime.timezone.utc)
    elif now.tzinfo is None:
        now = now.replace(tzinfo=datetime.timezone.utc)
    try:
        zone = ZoneInfo(zone_name)
    except Exception as exc:  # zoneinfo raises ZoneInfoNotFoundError, a KeyError subclass
        raise AgentError(f"unknown timezone {zone_name}") from exc
    return now.astimezone(zone).date().isoformat()


def name_matches(value: object, want: str) -> bool:
    if not want:
        return True
    text = str(value or "").strip()
    wanted = want.strip()
    if text.casefold() == wanted.casefold():
        return True
    return text.casefold().startswith(wanted.rstrip("/").casefold() + "/")


def block_matches(block: object, agent: str, project: str) -> bool:
    if not isinstance(block, dict):
        return False
    if agent and str(block.get("agent") or "").casefold() != agent.casefold():
        return False
    return name_matches(block.get("project"), project)


def cmd_verify(args: argparse.Namespace, scrub: Scrubber) -> int:
    cfg = load_config(args.config, scrub)
    if not cfg.get("server_url") or not cfg.get("token") or not cfg.get("collector_id"):
        raise AgentError("collector is not paired; run pair before verify")
    server = resolve_server(args, cfg)
    client = Client(server, scrub)
    open_admin(client, scrub)
    date = (args.date or "").strip()
    if not date:
        settings = client.get_json("/api/v1/settings")
        zone = str(settings.get("timezone") or "Asia/Seoul")
        date = date_in_zone(zone)
    if not re.fullmatch(r"\d{4}-\d{2}-\d{2}", date):
        raise UsageError("--date must be YYYY-MM-DD")
    listed = client.get_json("/api/v1/collectors")
    match = next(
        (
            item
            for item in (listed.get("collectors") or [])
            if isinstance(item, dict) and item.get("id") == cfg.get("collector_id")
        ),
        None,
    )
    if match is None:
        raise AgentError("paired collector is not listed")
    status = str(match.get("status") or "")
    query = {"date": date, "summary_only": "true", "merge_projects": "false"}
    if (args.agent or "").strip():
        query["agent"] = args.agent.strip()
    encoded = urllib.parse.urlencode(query)
    journal = client.get_json("/api/v1/journal?" + encoded)
    projects = client.get_json("/api/v1/views/projects?" + encoded)
    blocks = [
        block
        for block in (journal.get("blocks") or [])
        if block_matches(block, (args.agent or "").strip(), (args.project or "").strip())
    ]
    visible = [
        item
        for item in (projects.get("projects") or [])
        if isinstance(item, dict) and name_matches(item.get("project"), (args.project or "").strip())
    ]
    names = [str(item.get("project") or "") for item in visible if item.get("project")]
    shown = names[:20]
    project_text = ", ".join(shown) if shown else "-"
    if len(names) > len(shown):
        project_text += f" (+{len(names) - len(shown)})"
    emit(scrub, f"collector_id={match.get('id')} name={match.get('name') or ''} status={status or 'unknown'}")
    emit(scrub, f"journal_blocks={len(blocks)} date={date}")
    emit(scrub, f"projects={project_text}")
    problems = []
    if status != "online":
        problems.append(f"collector status is {status or 'unknown'}")
    if not blocks:
        problems.append(f"no journal blocks for {date}")
    if not visible:
        label = (args.project or "").strip() or "any project"
        problems.append(f"no projects visible for {date} ({label})")
    if problems:
        raise AgentError("verify: " + "; ".join(problems))
    emit(scrub, "verify ok")
    return 0


def preload_secrets(scrub: Scrubber, argv: list[str]) -> None:
    scrub.add(os.environ.get("AGENTLOG_ADMIN_PASSWORD", ""))
    index = 0
    while index < len(argv):
        arg = argv[index]
        if arg == "--code" and index + 1 < len(argv):
            scrub.add(argv[index + 1], min_len=6)
            index += 2
            continue
        if arg.startswith("--code="):
            scrub.add(arg.split("=", 1)[1], min_len=6)
        index += 1


class AgentParser(argparse.ArgumentParser):
    def error(self, message: str) -> None:
        raise UsageError(message)


def build_parser() -> AgentParser:
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument("--config", default="", help="config path (default ~/.config/agentlog/config.json)")
    common.add_argument("--server", default="", help="server origin; overrides the saved config")
    common.add_argument("--allow-insecure", action="store_true", help="allow plain http to a public host")

    parser = AgentParser(
        prog="agentlog-agent",
        description=(
            "Official AgentLog entrypoint for file-less AI agents. "
            "Follow docs/AGENT_SETUP.md. Secrets are never printed."
        ),
    )
    sub = parser.add_subparsers(dest="command", required=True)

    pair = sub.add_parser("pair", parents=[common], help="pair this collector and write config.json mode 0600")
    pair.add_argument("--code", default="", help="6-digit pairing code from the Web UI")
    pair.add_argument("--name", default="", help="collector display name (default: hostname)")
    pair.add_argument("--hostname", default="", help="hostname sent at register time")
    pair.add_argument("--force", action="store_true", help="register even if the same collector name exists")

    ingest = sub.add_parser("ingest", parents=[common], help="POST agentlog.v2 activity")
    ingest.add_argument("--input", default="", help="JSON or JSONL file, or - for stdin")
    ingest.add_argument("--agent", default="", help="convenience: agent id, usually grokbot")
    ingest.add_argument("--project", default="", help='convenience: project bucket, e.g. grokbot/<bot_name>')
    ingest.add_argument("--title", default="", help="convenience: short activity title")
    ingest.add_argument(
        "--outcome",
        default="",
        help="convenience: completed, failed, incomplete, or a short result sentence",
    )
    ingest.add_argument("--thread", default="", help="convenience: thread id (default: random)")
    ingest.add_argument("--event-id", default="", help="convenience: source_event_id (default: random)")
    ingest.add_argument("--model", default="", help="convenience: model name")

    heartbeat = sub.add_parser("heartbeat", parents=[common], help="send a collector heartbeat")
    heartbeat.add_argument("--loop", action="store_true", help="repeat until SIGTERM (pid-file guarded)")
    heartbeat.add_argument("--interval", type=int, default=None, help="loop interval seconds (default 90)")
    heartbeat.add_argument(
        "--allow-slow-interval",
        action="store_true",
        help=f"allow an interval of {DELAYED_THRESHOLD_SEC}s or more",
    )
    heartbeat.add_argument("--pid-file", default="", help="pid file used by --loop")
    heartbeat.add_argument("--hostname", default="", help="hostname reported in the heartbeat")

    verify = sub.add_parser("verify", parents=[common], help="check online status, journal, and projects")
    verify.add_argument("--date", default="", help="server-local YYYY-MM-DD (default: server timezone today)")
    verify.add_argument("--agent", default="", help="agent id that must appear in the journal")
    verify.add_argument("--project", default="", help="project name or grokbot/<bot_name> prefix")
    return parser


def configure_stdio() -> None:
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is not None:
            try:
                reconfigure(encoding="utf-8", errors="replace")
            except Exception:
                pass


def main(argv: list[str] | None = None) -> int:
    if argv is None:
        argv = sys.argv[1:]
    configure_stdio()
    scrub = Scrubber()
    preload_secrets(scrub, argv)
    try:
        args = build_parser().parse_args(argv)
        handler = {
            "pair": cmd_pair,
            "ingest": cmd_ingest,
            "heartbeat": cmd_heartbeat,
            "verify": cmd_verify,
        }[args.command]
        return handler(args, scrub)
    except UsageError as exc:
        print("agentlog-agent: " + scrub(str(exc)), file=sys.stderr)
        return 2
    except AgentError as exc:
        print("agentlog-agent: " + scrub(str(exc)), file=sys.stderr)
        return 1
    except BrokenPipeError:
        return 0
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main())
