"""Local HTTP fixtures for tui-snap. Never uses the user's Pantheon config."""

import json
import struct
import tempfile
import threading
import zlib
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit


def preview_png():
    def chunk(tag, data):
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data))

    width, height = 180, 90
    pixels = b"".join(b"\0" + bytes((16, y + 90, 215)) * width for y in range(height))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b""))


@contextmanager
def fixture_server(scenario):
    now = datetime.now(timezone.utc).replace(microsecond=0)
    started, earlier = ((now - timedelta(seconds=s)).isoformat() for s in (12, 240))
    url = "https://clock.apps.example.test"
    space = {"id": "clock", "name": "Clock", "stage": "live" if scenario == "live" else "building",
             "updated_at": started, "live_url": url if scenario == "live" else ""}
    other = {"id": "garden", "name": "Garden", "stage": "building", "updated_at": earlier}
    run = {"id": "chime", "space_id": "clock", "name": "chime", "status": "running",
           "intent": "Add a soft chime", "started_at": started, "model": "Fixture chat"}
    done = {"id": "clock-page", "space_id": "clock", "name": "timer", "status": "done",
            "intent": "Build the timer page", "started_at": earlier, "finished_at": started,
            "preview_url": "https://preview.example.test/clock", "screenshot_artifact_id": "shot"}
    step = {"run_id": run["id"], "seq": 1, "step_name": "edit_file", "summary": "edit_file index.html",
            "phase": "generate", "status": "running", "started_at": started}
    blocked = ([{"id": "question", "agent_id": run["id"], "space_id": "clock", "kind": "question",
                 "title": "Which sound should play?", "options": ["Soft chime", "Single beep", "Bell ding"],
                 "default": "Soft chime", "opened_at": started}] if scenario == "question" else [])

    def event(kind, name, created_at=started, **payload):
        return {"id": name, "project_id": "clock", "kind": kind, "created_at": created_at, "payload": payload}

    events = [event("user_msg", "prompt-page", earlier, text="Build a tiny timer page"),
              event("assistant_msg", "reply-page", earlier, text="The timer is ready to preview."),
              event("run_card", "card-page", earlier, space_id="clock", run_id=done["id"],
                    state="delivered", change_id="page", display_id="#1", diff_stat="2 files changed, +391/-0"),
              event("user_msg", "prompt-chime", text="Add a short sound when a session ends"),
              event("run_card", "card-chime", space_id="clock", run_id=run["id"], state="started",
                    change_id="sound", display_id="#2", text="Add a soft chime"),
              event("assistant_msg", "reply-chime", text="The chime is underway in Clock.")]
    if scenario == "live":
        events.append(event("run_card", "clock-live", space_id="clock", state="live", url=url))

    changes = [{"id": "page", "space_id": "clock", "run_id": done["id"], "number": 1,
                "title": "Build the timer page", "status": "landed", "updated_at": started,
                "preview_url": done["preview_url"], "additions": 391, "file_count": 2},
               {"id": "sound", "space_id": "clock", "run_id": run["id"], "number": 2,
                "title": "Add a soft chime", "status": "forging", "updated_at": started}]

    class Fixture(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, body, content_type="application/json", status=200):
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            path = urlsplit(self.path).path.removeprefix("/api/v1/")
            if path in {"realtime", "events"}:
                self.reply(b": fixture\n\n", "text/event-stream")
                return
            if path == "artifacts/shot/download":
                self.reply(preview_png(), "image/png")
                return
            payload = {
                "status": {"version": "v2.7.0", "foreground_model": "Fixture chat", "active_runs": 1,
                           "active_run_steps": {run["id"]: step}},
                "projects": {"projects": [space, other]}, "projects/clock": {"project": space},
                "projects/garden": {"project": other}, "stream/events": {"events": events},
                "snapshot": {"spaces": [space, other], "agents": [run, done], "blocked": blocked},
                "agents": {"agents": [run, done]}, "agents/chime": {"agent": run, "steps": [step]},
                "agents/clock-page": {"agent": done, "steps": [dict(step, status="done")]},
                "forge/changes": {"changes": changes},
            }.get(path)
            self.reply(json.dumps(payload or {}).encode(), status=200 if payload is not None else 404)

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
            path = urlsplit(self.path).path
            if path == "/api/v1/blocked/question/answer":
                blocked.clear()
                self.reply(b"{}")
            elif path == "/api/v1/stream/chat":
                data = json.dumps({"text": "Got it.", "model": "Fixture chat"})
                self.reply(f"event: done\ndata: {data}\n\n".encode(), "text/event-stream")
            else:
                self.reply(json.dumps({"suffix": "", "title": "", "message": body.get("message", "")}).encode())

    host = "127.0.0." + "1"
    with ThreadingHTTPServer((host, 0), Fixture) as server, tempfile.TemporaryDirectory(prefix="tui-snap-config-") as config:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            folder = Path(config, "pantheon")
            folder.mkdir()
            (folder / "config.toml").write_text("[ui]\nboot_splash = false\nghost_text = false\nhaptics = false\n")
            yield {"XDG_CONFIG_HOME": config, "XDG_DATA_HOME": config, "PANTHEON_URL": f"http://{host}:{server.server_port}",
                   "PANTHEON_TOKEN": "", "PANTHEON_THEME": "dark", "PANTHEON_INTELLIGENCE_PROVIDER": "off",
                   "PANTHEON_PROGRAM_STATUS": "off", "TERM_PROGRAM": "kitty", "TZ": "UTC"}
        finally:
            server.shutdown()
            thread.join()
