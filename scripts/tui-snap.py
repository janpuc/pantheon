#!/usr/bin/env -S uv run --quiet --with pyte python3 -B
"""tui-snap.py : run a TUI in a pseudo terminal, play keys, save screens as text, HTML and PNG.

Usage:
  scripts/tui-snap.py --out /tmp/snap/pantheon --cols 120 --rows 36 \
      --steps 'wait:3;snap:home;key:ctrl-p;wait:1;snap:picker;key:esc;key:ctrl-d' -- pantheon

Steps: wait:<sec>, type:<text>, key:<enter|esc|tab|shift-tab|up|down|left|right|ctrl-X|letter>, snap:<name>.
PNG needs the Playwright Chromium under ~/.cache/ms-playwright. Without it only .txt and .html.
"""
import argparse
import fcntl
import glob
import html
import os
import pty
import re
import select
import signal
import struct
import subprocess
import sys
import termios
import time
from contextlib import ExitStack

from tui_snap_fixture import fixture_server

import pyte

KEYS = {
    "enter": "\r", "lf": "\n", "csi-enter": "\x1b[13u", "esc": "\x1b", "tab": "\t", "backspace": "\x7f", "space": " ",
    "up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
    "shift-tab": "\x1b[Z", "shift-enter": "\x1b[13;2u", "pgup": "\x1b[5~", "pgdown": "\x1b[6~",
}

PALETTE = {
    "black": "#1d1f21", "red": "#cc6666", "green": "#b5bd68", "brown": "#f0c674", "yellow": "#f0c674",
    "blue": "#81a2be", "magenta": "#b294bb", "cyan": "#8abeb7", "white": "#c5c8c6",
    "brightblack": "#666666", "brightred": "#d54e53", "brightgreen": "#b9ca4a", "brightyellow": "#e7c547",
    "brightblue": "#7aa6da", "brightmagenta": "#c397d8", "brightcyan": "#70c0b1", "brightwhite": "#eaeaea",
}
FG, BG = "#d4d4d4", "#16181a"


def color(value, default):
    if value in ("default", None, ""):
        return default
    if value in PALETTE:
        return PALETTE[value]
    if len(value) == 6 and all(c in "0123456789abcdefABCDEF" for c in value):
        return "#" + value
    return default


def key_bytes(name):
    if name.startswith("ctrl-") and len(name) == 6:
        return chr(ord(name[5].lower()) - 96)
    return name if len(name) == 1 and name.isprintable() else KEYS[name]


def render_html(screen):
    rows = []
    for y in range(screen.lines):
        line = screen.buffer[y]
        spans, cur, text = [], None, []
        for x in range(screen.columns):
            ch = line[x]
            fg, bg = color(ch.fg, FG), color(ch.bg, BG)
            if ch.reverse:
                fg, bg = bg, fg
            style = (fg, bg, ch.bold, ch.italics, ch.underscore)
            if style != cur and text:
                spans.append((cur, "".join(text)))
                text = []
            cur = style
            text.append(ch.data or " ")
        if text:
            spans.append((cur, "".join(text)))
        out = []
        for (fg, bg, bold, ital, under), t in spans:
            css = f"color:{fg};background:{bg}"
            if bold:
                css += ";font-weight:700"
            if ital:
                css += ";font-style:italic"
            if under:
                css += ";text-decoration:underline"
            out.append(f'<span style="{css}">{html.escape(t)}</span>')
        rows.append("".join(out))
    body = "\n".join(rows)
    return ("<!doctype html><meta charset=utf-8><style>body{margin:0;background:" + BG + "}"
            "pre{margin:0;padding:12px;font:14px/1.25 'DejaVu Sans Mono','Menlo',monospace;}</style>"
            f"<pre>{body}</pre>")


def chrome():
    found = sorted(glob.glob(os.path.expanduser("~/.cache/ms-playwright/chromium-*/chrome-*/chrome")))
    return found[-1] if found else None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--cols", type=int, default=120)
    ap.add_argument("--rows", type=int, default=36)
    ap.add_argument("--fixture", choices=["stream", "question", "live"], help="Use a seeded local server and an isolated client config")
    ap.add_argument("--text-only", action="store_true", help="Write only text snapshots")
    ap.add_argument("--steps", default="wait:3;snap:screen")
    ap.add_argument("cmd", nargs=argparse.REMAINDER)
    a = ap.parse_args()
    cmd = a.cmd[1:] if a.cmd and a.cmd[0] == "--" else a.cmd
    if not cmd:
        sys.exit("missing command")
    os.makedirs(os.path.dirname(os.path.abspath(a.out)), exist_ok=True)

    with ExitStack() as cleanup:
        env = cleanup.enter_context(fixture_server(a.fixture)) if a.fixture else {}
        play(a, cmd, env, cleanup)


def play(a, cmd, fixture_env, cleanup):
    screen = pyte.Screen(a.cols, a.rows)
    stream = pyte.ByteStream(screen)
    pid, fd = pty.fork()
    if pid == 0:
        env = dict(os.environ, TERM="xterm-256color", COLORTERM="truecolor", COLUMNS=str(a.cols), LINES=str(a.rows))
        env.update(fixture_env)
        os.execvpe(cmd[0], cmd, env)
    def terminate_child():
        try:
            os.kill(pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        try:
            os.waitpid(pid, 0)
        except ChildProcessError:
            pass
        os.close(fd)

    cleanup.callback(terminate_child)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", a.rows, a.cols, 0, 0))
    # Answer terminal queries such as cursor position and device attributes.
    screen.write_process_input = lambda data: os.write(fd, data.encode())

    pending = b""

    def feed(data):
        # pyte does not implement APC. It consumes an upload as printable text.
        nonlocal pending
        pending += data
        start = b"\x1b_G"
        while (a := pending.find(start)) >= 0:
            stream.feed(pending[:a])
            pending = pending[a:]
            end = pending.find(b"\x1b\\", len(start))
            if end < 0:
                return
            pending = pending[end + 2:]
        keep = next((i for i in (2, 1) if pending.endswith(start[:i])), 0)
        if keep:
            stream.feed(pending[:-keep])
            pending = pending[-keep:]
        else:
            stream.feed(pending)
            pending = b""

    def pump(seconds):
        end = time.monotonic() + seconds
        while True:
            left = end - time.monotonic()
            if left <= 0:
                return
            r, _, _ = select.select([fd], [], [], min(left, 0.05))
            if r:
                try:
                    data = os.read(fd, 65536)
                except OSError:
                    return
                if not data:
                    return
                feed(data)

    browser = None if a.text_only else chrome()
    for step in a.steps.split(";"):
        step = step.strip()
        if not step:
            continue
        kind, _, arg = step.partition(":")
        if kind == "wait":
            pump(float(arg))
        elif kind == "type":
            os.write(fd, arg.encode())
            pump(0.3)
        elif kind == "key":
            os.write(fd, key_bytes(arg).encode())
            pump(0.4)
        elif kind == "snap":
            pump(0.3)
            base = f"{a.out}-{arg}"
            with open(base + ".txt", "w") as f:
                for line in screen.display:
                    if "\U0010eeee" in line:
                        line = re.sub("\U0010eeee[\\u0300-\\u05ff]*", "░", line)
                    f.write(line.rstrip() + "\n")
            if not a.text_only:
                with open(base + ".html", "w") as f:
                    f.write(render_html(screen))
            if browser:
                w, h = a.cols * 9 + 40, a.rows * 18 + 40
                subprocess.run([browser, "--headless", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
                                f"--window-size={w},{h}", f"--screenshot={base}.png", "file://" + base + ".html"],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=60)
            print(base)
        else:
            sys.exit(f"unknown step {step}")

if __name__ == "__main__":
    main()
