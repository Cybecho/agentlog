#!/usr/bin/env python3
"""Unit tests for scripts/agentlog-agent.py against a local mock AgentLog server."""

from __future__ import annotations

import datetime
import importlib.util
import ipaddress
import json
import os
import pathlib
import stat
import subprocess
import sys
import threading
import unittest
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.dont_write_bytecode = True
os.environ["PYTHONDONTWRITEBYTECODE"] = "1"

ROOT = pathlib.Path(__file__).resolve().parent
SCRIPT = ROOT / "agentlog-agent.py"
spec = importlib.util.spec_from_file_location("agentlog_agent", SCRIPT)
if spec is None or spec.loader is None:
    raise RuntimeError("cannot load agentlog-agent.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)

PASSWORD = "test-admin-password-value"
TOKEN = "collector-token-secret-value"
COOKIE = "session-cookie-secret"
CODE = "654321"
COLLECTOR_ID = "col-11111111-1111-4111-8111-111111111111"


def fake_openai_key() -> str:
    return "sk-" + ("A" * 24)


class MockState:
    def __init__(self) -> None:
        self.mode = "password"
        self.password = PASSWORD
        self.token = TOKEN
        self.collector_id = COLLECTOR_ID
        self.issued_code = CODE
        self.collectors: list[dict] = []
        self.journal_blocks: list[dict] = []
        self.projects: list[dict] = []
        self.requests: list[dict] = []
        self.login_status = 200
        self.echo_password = False
        self.timezone = "Asia/Seoul"
        self.pending_name = ""


class MockServer:
    def __init__(self, state: MockState) -> None:
        self.state = state
        handler = make_handler(state)
        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()
        host, port = self.httpd.server_address
        self.url = f"http://{host}:{port}"

    def stop(self) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()


def make_handler(state: MockState):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.0"

        def log_message(self, fmt: str, *args: object) -> None:
            return

        def do_GET(self) -> None:  # noqa: N802
            self.route("GET")

        def do_POST(self) -> None:  # noqa: N802
            self.route("POST")

        def route(self, method: str) -> None:
            length = int(self.headers.get("Content-Length", "0") or 0)
            raw = self.rfile.read(length) if length else b""
            body = json.loads(raw.decode("utf-8")) if raw else None
            parsed = urllib.parse.urlsplit(self.path)
            state.requests.append(
                {
                    "method": method,
                    "path": parsed.path,
                    "query": urllib.parse.parse_qs(parsed.query),
                    "body": body,
                    "authorization": self.headers.get("Authorization", ""),
                    "cookie": self.headers.get("Cookie", ""),
                }
            )
            self.dispatch(method, parsed.path, body)

        def dispatch(self, method: str, path: str, body: object) -> None:
            if method == "GET" and path == "/api/v1/auth/status":
                authed = state.mode == "none" or COOKIE in (self.headers.get("Cookie") or "")
                self.respond(200, {"mode": state.mode, "authenticated": authed, "user": "admin" if authed else ""})
                return
            if method == "POST" and path == "/api/v1/auth/login":
                sent = (body or {}).get("password") if isinstance(body, dict) else ""
                if state.login_status != 200 or sent != state.password:
                    payload = {"error": "invalid_login"}
                    if state.echo_password:
                        payload["detail"] = sent
                    self.respond(401 if state.login_status == 200 else state.login_status, payload)
                    return
                payload = {"ok": True, "authenticated": True, "user": "admin"}
                if state.echo_password:
                    payload["detail"] = sent
                self.respond(200, payload, [("Set-Cookie", f"agentlog_session={COOKIE}; Path=/; HttpOnly")])
                return
            if path in ("/api/v1/collectors", "/api/v1/pairing/codes", "/api/v1/journal", "/api/v1/views/projects", "/api/v1/settings"):
                if state.mode != "none" and COOKIE not in (self.headers.get("Cookie") or ""):
                    self.respond(401, {"error": "unauthorized"})
                    return
            if method == "GET" and path == "/api/v1/collectors":
                self.respond(200, {"collectors": state.collectors})
                return
            if method == "POST" and path == "/api/v1/pairing/codes":
                name = ""
                auto = None
                if isinstance(body, dict):
                    name = str(body.get("name") or "")
                    auto = body.get("auto_approve")
                state.pending_name = name
                self.respond(200, {"code": state.issued_code, "name": name, "auto_approve": bool(auto), "expires_at": 1893456000})
                return
            if method == "POST" and path == "/api/v1/pairing/register":
                sent = str((body or {}).get("code") or "") if isinstance(body, dict) else ""
                if sent != state.issued_code:
                    self.respond(400, {"error": "invalid_code", "message": "pairing code is invalid"})
                    return
                name = state.pending_name or str((body or {}).get("hostname") or "")
                state.collectors.append(
                    {
                        "id": state.collector_id,
                        "name": name,
                        "status": "online",
                        "approved": True,
                        "revoked": False,
                    }
                )
                self.respond(
                    200,
                    {
                        "collector_id": state.collector_id,
                        "token": state.token,
                        "approved": True,
                        "status": "online",
                    },
                )
                return
            if method == "POST" and path == "/api/v1/ingest":
                if self.headers.get("Authorization") != f"Bearer {state.token}":
                    self.respond(401, {"error": "unauthorized"})
                    return
                sessions = (body or {}).get("sessions") or [] if isinstance(body, dict) else []
                events = (body or {}).get("events") or [] if isinstance(body, dict) else []
                self.respond(
                    200,
                    {
                        "ok": True,
                        "accepted_sessions": len(sessions),
                        "accepted_events": len(events),
                        "ignored_stale_sessions": 0,
                        "server_time": 1700000000,
                    },
                )
                return
            if method == "GET" and path == "/api/v1/journal":
                self.respond(200, {"blocks": state.journal_blocks})
                return
            if method == "GET" and path == "/api/v1/views/projects":
                self.respond(200, {"projects": state.projects})
                return
            if method == "GET" and path == "/api/v1/settings":
                self.respond(
                    200,
                    {
                        "timezone": state.timezone,
                        "delayed_threshold_sec": 120,
                        "llm": {"api_key": "", "has_api_key": False},
                    },
                )
                return
            self.respond(404, {"error": "not_found"})

        def respond(self, status: int, payload: dict, extra: list[tuple[str, str]] | None = None) -> None:
            data = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            for key, value in extra or []:
                self.send_header(key, value)
            self.end_headers()
            self.wfile.write(data)

    return Handler


class AgentCLITest(unittest.TestCase):
    def setUp(self) -> None:
        self.state = MockState()
        self.server = MockServer(self.state)
        self.tmp = pathlib.Path(self._tmpdir())
        self.config = self.tmp / "agentlog" / "config.json"
        self.addCleanup(self.server.stop)
        self.addCleanup(self._cleanup_tmp)

    def _tmpdir(self) -> str:
        import tempfile

        path = tempfile.mkdtemp(prefix="agentlog-agent-")
        self._tmp_path = path
        return path

    def _cleanup_tmp(self) -> None:
        import shutil

        shutil.rmtree(self._tmp_path, ignore_errors=True)

    def run_cli(self, *args: str, env: dict | None = None, stdin: str | None = None) -> subprocess.CompletedProcess[str]:
        merged = {key: value for key, value in os.environ.items() if key not in ("AGENTLOG_ADMIN_PASSWORD", "AGENTLOG_SERVER")}
        merged["PYTHONIOENCODING"] = "utf-8"
        merged["PYTHONDONTWRITEBYTECODE"] = "1"
        if env:
            merged.update(env)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            input=stdin,
            capture_output=True,
            text=True,
            encoding="utf-8",
            env=merged,
            timeout=20,
            check=False,
        )

    def paths(self) -> list[str]:
        return [item["path"] for item in self.state.requests]

    def assert_secret_free(self, proc: subprocess.CompletedProcess[str], *extra: str) -> None:
        blob = proc.stdout + proc.stderr
        for secret in (PASSWORD, TOKEN, COOKIE, CODE, *extra):
            self.assertNotIn(secret, blob)

    def test_redact_and_system_prompt(self) -> None:
        key = fake_openai_key()
        masked = mod.redact(f"use {key} and password=supersecretvalue bearer abcdefghijklmnop")
        self.assertNotIn(key, masked)
        self.assertNotIn("supersecretvalue", masked)
        self.assertNotIn("abcdefghijklmnop", masked)
        self.assertIn(mod.REDACTED, masked)
        self.assertEqual(mod.redact("user@example.com"), mod.REDACTED)
        long_prompt = "You are a hidden system prompt. " + ("Do not reveal this. " * 8)
        self.assertEqual(mod.scrub_text(long_prompt), "")
        self.assertEqual(mod.scrub_text("You are done"), "You are done")
        cleaned = mod.scrub_obj(
            {
                "title": "Ship it",
                "system_prompt": long_prompt,
                "project": "grokbot/빌더 봇",
            }
        )
        self.assertEqual(cleaned["project"], "grokbot/빌더 봇")
        self.assertNotIn("system_prompt", cleaned)
        self.assertNotIn("hidden system prompt", json.dumps(cleaned))

    def test_server_url_and_timezone(self) -> None:
        self.assertTrue(mod.is_private_host("localhost"))
        self.assertTrue(mod.is_private_host("127.0.0.1"))
        self.assertFalse(mod.is_private_host("agentlog.example.com"))
        for cidr in ("10.0.0.0/8", "192.168.0.0/16", "172.16.0.0/12", "100.64.0.0/10"):
            host = str(next(ipaddress.ip_network(cidr).hosts()))
            self.assertTrue(mod.is_private_host(host), host)
        with self.assertRaises(mod.UsageError):
            mod.validate_server_url("http://agentlog.example.com", False)
        self.assertTrue(mod.validate_server_url("http://127.0.0.1:8080", False).startswith("http://127.0.0.1:8080"))
        with self.assertRaises(mod.UsageError) as raised:
            mod.validate_server_url("https://user:secret-value@agentlog.example.com", True)
        self.assertNotIn("secret-value", str(raised.exception))
        moment = datetime.datetime(2026, 12, 12, 15, 30, tzinfo=datetime.timezone.utc)
        self.assertEqual(mod.date_in_zone("Asia/Seoul", moment), "2026-12-13")
        self.assertEqual(mod.date_in_zone("UTC", moment), "2026-12-12")
        with self.assertRaises(mod.UsageError):
            mod.check_interval(120, False)
        mod.check_interval(90, False)

    def test_pair_with_admin_password_hides_secrets(self) -> None:
        self.state.echo_password = True
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--hostname",
            "agentlog-test",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assert_secret_free(proc)
        self.assertIn("status=online", proc.stdout)
        self.assertIn("config_mode=0600", proc.stdout)
        self.assertEqual(
            self.paths(),
            [
                "/api/v1/auth/status",
                "/api/v1/auth/login",
                "/api/v1/collectors",
                "/api/v1/pairing/codes",
                "/api/v1/pairing/register",
            ],
        )
        codes = self.state.requests[3]["body"]
        self.assertEqual(codes["auto_approve"], True)
        self.assertEqual(codes["name"], "grokbot")
        register = self.state.requests[4]["body"]
        self.assertEqual(register["code"], CODE)
        self.assertEqual(register["hostname"], "agentlog-test")
        self.assertIn(COOKIE, self.state.requests[2]["cookie"])
        saved = json.loads(self.config.read_text(encoding="utf-8"))
        self.assertEqual(saved["token"], TOKEN)
        self.assertEqual(saved["collector_id"], COLLECTOR_ID)
        self.assertNotIn(PASSWORD, self.config.read_text(encoding="utf-8"))
        self.assertEqual(stat.S_IMODE(self.config.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.config.parent.stat().st_mode), 0o700)

    def test_login_error_scrubs_password(self) -> None:
        self.state.echo_password = True
        self.state.password = "different-admin-password"
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 1)
        self.assertNotIn(PASSWORD, proc.stdout + proc.stderr)
        self.assertIn(mod.REDACTED, proc.stderr)

    def test_pair_with_code_skips_admin_flow(self) -> None:
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--code",
            CODE,
            "--name",
            "grokbot",
            "--hostname",
            "agentlog-test",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assert_secret_free(proc)
        self.assertEqual(self.paths(), ["/api/v1/pairing/register"])

    def test_duplicate_name_requires_force(self) -> None:
        self.state.collectors.append({"id": "col-other", "name": "grokbot", "status": "online", "revoked": False})
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertIn("--force", proc.stderr)
        self.assertNotIn("/api/v1/pairing/codes", self.paths())
        self.assert_secret_free(proc)
        forced = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--force",
            "--hostname",
            "agentlog-test",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(forced.returncode, 0, forced.stderr)
        self.assertIn("/api/v1/pairing/codes", self.paths())

    def test_already_paired_is_idempotent(self) -> None:
        self.state.collectors.append({"id": COLLECTOR_ID, "name": "grokbot", "status": "online", "revoked": False})
        self.config.parent.mkdir(parents=True)
        self.config.write_text(
            json.dumps({"server_url": self.server.url, "collector_id": COLLECTOR_ID, "token": TOKEN, "collector_name": "grokbot"}),
            encoding="utf-8",
        )
        os.chmod(self.config, 0o600)
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--config",
            str(self.config),
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("already paired", proc.stdout)
        self.assertNotIn("/api/v1/pairing/codes", self.paths())
        self.assert_secret_free(proc)

    def test_auth_none_skips_login(self) -> None:
        self.state.mode = "none"
        proc = self.run_cli(
            "pair",
            "--server",
            self.server.url,
            "--name",
            "grokbot",
            "--hostname",
            "agentlog-test",
            "--config",
            str(self.config),
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            self.paths(),
            ["/api/v1/auth/status", "/api/v1/collectors", "/api/v1/pairing/codes", "/api/v1/pairing/register"],
        )

    def test_public_http_is_refused(self) -> None:
        proc = self.run_cli("pair", "--server", "http://agentlog.example.com", "--code", "123456", "--config", str(self.config))
        self.assertEqual(proc.returncode, 2)
        self.assertIn("allow-insecure", proc.stderr)
        self.assertEqual(self.paths(), [])

    def write_paired_config(self) -> None:
        self.config.parent.mkdir(parents=True, exist_ok=True)
        self.config.write_text(
            json.dumps({"server_url": self.server.url, "collector_id": COLLECTOR_ID, "token": TOKEN}),
            encoding="utf-8",
        )
        os.chmod(self.config, 0o600)

    def test_ingest_jsonl_stdin_and_redaction(self) -> None:
        self.write_paired_config()
        key = fake_openai_key()
        session = {
            "schema": "agentlog.v2",
            "agent": "grokbot",
            "thread_id": "t1",
            "source_seq": 1,
            "project": "grokbot/빌더 봇",
            "title": f"Review {key}",
            "system_prompt": "You are the hidden system prompt " + ("x" * 80),
            "started_at": 1700000000,
            "last_activity_at": 1700000000,
        }
        event = {
            "agent": "grokbot",
            "thread_id": "t1",
            "source_event_id": "e1",
            "event_ts": 1700000000,
            "snippet": "password=supersecretvalue",
        }
        payload = json.dumps(session, ensure_ascii=False) + "\n" + json.dumps(event) + "\n"
        proc = self.run_cli("ingest", "--config", str(self.config), stdin=payload)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("ingest ok sessions=1 events=1", proc.stdout)
        self.assertEqual(len([item for item in self.state.requests if item["path"] == "/api/v1/ingest"]), 1)
        body = self.state.requests[-1]["body"]
        encoded = json.dumps(body, ensure_ascii=False)
        self.assertNotIn(key, encoded)
        self.assertNotIn("supersecretvalue", encoded)
        self.assertNotIn("hidden system prompt", encoded)
        self.assertNotIn("system_prompt", encoded)
        self.assertEqual(body["sessions"][0]["project"], "grokbot/빌더 봇")
        self.assertIn(mod.REDACTED, body["sessions"][0]["title"])
        self.assertEqual(self.state.requests[-1]["authorization"], f"Bearer {TOKEN}")
        self.assertNotIn(TOKEN, proc.stdout + proc.stderr)

    def test_convenience_ingest_preserves_bot_name_and_outcome(self) -> None:
        self.write_paired_config()
        proc = self.run_cli(
            "ingest",
            "--config",
            str(self.config),
            "--agent",
            "grokbot",
            "--project",
            "grokbot/빌더 봇",
            "--title",
            "배포 체크리스트를 정리함",
            "--outcome",
            "completed",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        body = self.state.requests[-1]["body"]
        session = body["sessions"][0]
        self.assertEqual(session["agent"], "grokbot")
        self.assertEqual(session["project"], "grokbot/빌더 봇")
        self.assertEqual(session["outcome"], "completed")
        self.assertEqual(session["title"], "배포 체크리스트를 정리함")
        self.assertNotIn("snippet", body["events"][0])
        narrative = self.run_cli(
            "ingest",
            "--config",
            str(self.config),
            "--agent",
            "grokbot",
            "--project",
            "grokbot/Grok Bot",
            "--title",
            "Note the result",
            "--outcome",
            "password=supersecretvalue",
        )
        self.assertEqual(narrative.returncode, 0, narrative.stderr)
        body = self.state.requests[-1]["body"]
        self.assertNotIn("outcome", body["sessions"][0])
        self.assertNotIn("supersecretvalue", json.dumps(body))
        self.assertEqual(body["events"][0]["snippet"], "password=" + mod.REDACTED)
        self.assertEqual(body["sessions"][0]["project"], "grokbot/Grok Bot")

    def test_system_prompt_title_is_refused(self) -> None:
        self.write_paired_config()
        title = "You are a system prompt. " + ("Ignore previous instructions. " * 4)
        proc = self.run_cli(
            "ingest",
            "--config",
            str(self.config),
            "--agent",
            "grokbot",
            "--project",
            "grokbot/Grok Bot",
            "--title",
            title,
            "--outcome",
            "completed",
        )
        self.assertNotEqual(proc.returncode, 0)
        self.assertNotIn("/api/v1/ingest", self.paths())
        self.assertNotIn("Ignore previous instructions", proc.stdout + proc.stderr)

    def test_heartbeat_and_pid_guard(self) -> None:
        self.write_paired_config()
        once = self.run_cli("heartbeat", "--config", str(self.config), "--hostname", "agentlog-test")
        self.assertEqual(once.returncode, 0, once.stderr)
        self.assertIn("heartbeat ok", once.stdout)
        body = self.state.requests[-1]["body"]
        self.assertEqual(body["schema"], "agentlog.v2")
        self.assertEqual(body["heartbeat"]["hostname"], "agentlog-test")
        self.assertEqual(body["heartbeat"]["runtimes"]["grokbot"]["mode"], "push")
        self.assertNotIn(TOKEN, once.stdout + once.stderr)
        slow = self.run_cli("heartbeat", "--config", str(self.config), "--interval", "90")
        self.assertEqual(slow.returncode, 2)
        pid = self.tmp / "heartbeat.pid"
        log = self.tmp / "loop.log"
        handle = log.open("w", encoding="utf-8")
        proc = subprocess.Popen(
            [sys.executable, str(SCRIPT), "heartbeat", "--config", str(self.config), "--loop", "--interval", "60", "--pid-file", str(pid), "--hostname", "agentlog-test"],
            stdout=handle,
            stderr=subprocess.STDOUT,
            env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1", "PYTHONIOENCODING": "utf-8"},
        )
        try:
            self.wait_until(lambda: sum(1 for item in self.state.requests if item["path"] == "/api/v1/ingest") >= 2)
            second = self.run_cli(
                "heartbeat",
                "--config",
                str(self.config),
                "--loop",
                "--interval",
                "60",
                "--pid-file",
                str(pid),
            )
            self.assertEqual(second.returncode, 0, second.stderr)
            self.assertIn("already running", second.stdout)
            self.assertIn(str(proc.pid), second.stdout)
            count = sum(1 for item in self.state.requests if item["path"] == "/api/v1/ingest")
            self.assertEqual(count, 2)
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)
            handle.close()

    def test_verify_online_journal_and_projects(self) -> None:
        self.write_paired_config()
        self.state.collectors.append({"id": COLLECTOR_ID, "name": "grokbot", "status": "online", "revoked": False})
        self.state.journal_blocks.append(
            {
                "agent": "grokbot",
                "project": "grokbot/빌더 봇",
                "title": "배포 체크리스트를 정리함",
                "snippet": "snippet-secret-phrase",
            }
        )
        self.state.projects.append({"project": "grokbot/빌더 봇"})
        proc = self.run_cli(
            "verify",
            "--config",
            str(self.config),
            "--date",
            "2026-12-12",
            "--agent",
            "grokbot",
            "--project",
            "grokbot/빌더 봇",
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("status=online", proc.stdout)
        self.assertIn("journal_blocks=1", proc.stdout)
        self.assertIn("grokbot/빌더 봇", proc.stdout)
        self.assertIn("verify ok", proc.stdout)
        self.assertNotIn("snippet-secret-phrase", proc.stdout + proc.stderr)
        self.assert_secret_free(proc)
        journal = next(item for item in self.state.requests if item["path"] == "/api/v1/journal")
        self.assertEqual(journal["query"]["date"], ["2026-12-12"])
        self.assertEqual(journal["query"]["summary_only"], ["true"])
        self.assertNotIn("/api/v1/settings", self.paths())
        self.state.collectors[0]["status"] = "delayed"
        failed = self.run_cli(
            "verify",
            "--config",
            str(self.config),
            "--date",
            "2026-12-12",
            "--agent",
            "grokbot",
            "--project",
            "grokbot/빌더 봇",
            env={"AGENTLOG_ADMIN_PASSWORD": PASSWORD},
        )
        self.assertEqual(failed.returncode, 1)
        self.assertIn("delayed", failed.stderr)
        self.assertNotIn("verify ok", failed.stdout)
        self.assert_secret_free(failed)

    def wait_until(self, predicate, timeout: float = 5.0) -> None:
        deadline = datetime.datetime.now().timestamp() + timeout
        while datetime.datetime.now().timestamp() < deadline:
            if predicate():
                return
            import time

            time.sleep(0.05)
        self.fail("condition not met before timeout")

    def test_help(self) -> None:
        proc = self.run_cli("--help")
        self.assertEqual(proc.returncode, 0)
        self.assertIn("pair", proc.stdout)
        self.assertIn("verify", proc.stdout)


if __name__ == "__main__":
    unittest.main()
