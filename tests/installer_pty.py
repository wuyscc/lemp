#!/usr/bin/env python3
"""Optional integration tests. Run with python3 tests/installer_pty.py on Unix.

Uses a real PTY, the shell bootstrap, and a Go prompt driver. Requires Python 3,
Go, and the installer tools already used by tests/install_test.sh.
"""

import fcntl
import hashlib
import io
import os
from pathlib import Path
import pty
import select
import signal
import struct
import subprocess
import tarfile
import tempfile
import termios
import time
import unittest


ROOT = Path(__file__).resolve().parents[1]


class Terminal:
    def __init__(self, test):
        self.test = test
        self.master, self.slave = pty.openpty()
        test.addCleanup(os.close, self.master)
        test.addCleanup(os.close, self.slave)
        self.output = bytearray()
        self.original = self.settings()

    def settings(self):
        settings = termios.tcgetattr(self.slave)
        # Darwin may set PENDIN while recanonicalizing pending input.
        settings[3] &= ~getattr(termios, "PENDIN", 0)
        return settings

    def resize(self, columns, rows):
        fcntl.ioctl(self.slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, columns, 0, 0))

    def start(self, command, env=None, stdin=None):
        clean_env = {key: value for key, value in os.environ.items() if not key.startswith("MEOW_")}
        clean_env.update(TERM="xterm")
        clean_env.update(env or {})
        self.process = subprocess.Popen(
            command,
            stdin=self.slave if stdin is None else stdin,
            stdout=self.slave,
            stderr=self.slave,
            env=clean_env,
            cwd=ROOT,
        )
        self.test.addCleanup(self.stop)

    def stop(self):
        if self.process.poll() is None:
            self.process.kill()
            self.process.wait(timeout=5)

    def wait_for(self, marker):
        deadline = time.monotonic() + 5
        while marker not in self.output:
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not select.select([self.master], [], [], remaining)[0]:
                self.test.fail(f"terminal did not print {marker!r}. Output: {self.output!r}")
            self.output.extend(os.read(self.master, 4096))

    def send(self, keys):
        os.write(self.master, keys)

    def wait(self, status=0):
        self.test.assertEqual(self.process.wait(timeout=5), status, self.output)
        self.test.assertEqual(self.settings(), self.original, "terminal settings were not restored")


class GoPrompts(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        work = tempfile.TemporaryDirectory()
        cls.addClassCleanup(work.cleanup)
        cls.driver = Path(work.name) / "prompt-driver"
        subprocess.run(
            ["go", "build", "-o", cls.driver, "./internal/core/ui/testdata/terminal"],
            cwd=ROOT,
            check=True,
        )

    def start(self, term="xterm"):
        tty = Terminal(self)
        tty.start([self.driver], {"TERM": term})
        return tty

    def test_checkbox_default_and_confirmation_with_buffered_keys(self):
        tty = self.start()
        tty.wait_for(b"Space toggle")
        # Select both versions, choose the second default, and confirm with Y.
        tty.send(b"\x1b[B \r\x1bOB\rY")
        tty.wait_for(b"install=true")
        self.assertIn(b"versions=[8.2 8.3]", tty.output)
        self.assertIn(b"default=8.3", tty.output)
        tty.wait()

    def test_confirmation_defaults_to_cancel(self):
        tty = self.start()
        tty.wait_for(b"Space toggle")
        tty.send(b"\r\r\r")
        tty.wait_for(b"install=false")
        tty.wait()

    def test_escape_and_control_keys_restore_terminal(self):
        for keys in (b"\x1b", b"\x03", b"\x04"):
            with self.subTest(keys=keys):
                tty = self.start()
                tty.wait_for(b"Space toggle")
                tty.send(keys)
                tty.wait_for(b"selection cancelled")
                tty.wait()

    def test_signals_restore_terminal(self):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=sig):
                tty = self.start()
                tty.wait_for(b"Space toggle")
                tty.process.send_signal(sig)
                tty.wait_for(b"selection cancelled")
                tty.wait()

    def test_dumb_terminal_uses_line_prompts(self):
        tty = self.start("dumb")
        tty.wait_for(b"Select options (comma-separated)")
        tty.send(b"2,1\n2\ny\n")
        tty.wait_for(b"install=true")
        self.assertIn(b"versions=[8.3 8.2]", tty.output)
        self.assertIn(b"default=8.3", tty.output)
        tty.wait()


class SetupScreens(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        work = tempfile.TemporaryDirectory()
        cls.addClassCleanup(work.cleanup)
        cls.driver = Path(work.name) / "installer-driver"
        subprocess.run(
            ["go", "test", "-c", "-o", cls.driver, "./internal/cli"],
            cwd=ROOT,
            check=True,
        )

    def start(self, mode, columns=80, rows=24):
        tty = Terminal(self)
        tty.resize(columns, rows)
        tty.start(
            [self.driver, "-test.run", "^TestInstallTerminalDriver$"],
            {"MEOW_TEST_INSTALL_SCREEN": mode, "NO_COLOR": "1"},
        )
        return tty

    def test_guided_review_opens_php_editor_and_cancels_after_resize(self):
        tty = self.start("wizard")
        tty.wait_for(b"What would you like to set up?")
        tty.send(b"\r")
        tty.wait_for(b"Default PHP for new sites: 8.4")
        tty.send(b"p")
        tty.wait_for(b"Which PHP versions should be shown?")
        tty.send(b"\r")
        tty.wait_for(b"PHP versions")
        tty.send(b"\r")
        tty.resize(40, 10)
        tty.process.send_signal(signal.SIGWINCH)
        tty.send(b"\x1b")
        tty.wait_for(b"Installation cancelled")
        self.assertNotIn(b"Nginx release track", tty.output)
        self.assertNotIn(b"\x1b[36m", tty.output)
        tty.wait()

    def test_compact_review_groups_settings_and_returns_to_cancel(self):
        tty = self.start("wizard", columns=40, rows=10)
        tty.wait_for(b"What would you like to set up?")
        tty.send(b"\r")
        tty.wait_for(b"Change settings")
        self.assertIn(b"PHP 8.4 (default)", tty.output)
        self.assertIn(b"Install  > Cancel", tty.output)
        self.assertNotIn(b"Edit PHP", tty.output)
        tty.send(b"\x1b[B\r")
        tty.wait_for(b"Back to review")
        tty.wait_for(b"P  Edit PHP")
        tty.send(b"\r\r")
        tty.wait_for(b"Installation cancelled")
        tty.wait()

    def test_inline_progress_reaches_optional_work_and_waits_for_cancel(self):
        tty = self.start("progress")
        tty.wait_for(b"Waiting for the certificate")
        tty.wait_for(b"Completed  Finalizing the core stack")
        tty.wait_for(b"Up next  Install Certbot")
        tty.wait_for(b"Ctrl+C to stop")
        tty.send(b"\x03")
        tty.wait_for(b"Worker stopped")
        self.assertIn(b"Finalizing the core stack", tty.output)
        self.assertIn(b"Starting panel services", tty.output)
        self.assertNotIn(b"\x1b[?1049h", tty.output)
        tty.wait()


class ShellBootstrap(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        releases = tempfile.TemporaryDirectory()
        cls.addClassCleanup(releases.cleanup)
        cls.releases = Path(releases.name)
        for arch in ("amd64", "arm64"):
            for prefix, binaries in (("cli-", ("meow",)), ("", ("meow", "meow-panel"))):
                archive = cls.releases / f"meowlemp-{prefix}linux-{arch}.tar.gz"
                with tarfile.open(archive, "w:gz") as output:
                    script = b"#!/bin/sh\nexit 0\n"
                    for binary in binaries:
                        member = tarfile.TarInfo(binary)
                        member.size = len(script)
                        member.mode = 0o755
                        output.addfile(member, io.BytesIO(script))
                checksum = hashlib.sha256(archive.read_bytes()).hexdigest()
                archive.with_suffix(".gz.sha256").write_text(f"{checksum}  {archive.name}\n")

    def start(self, term="xterm"):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        tty = Terminal(self)
        binary_dir = Path(work.name) / "bin"
        tty.start(
            ["sh", ROOT / "install.sh"],
            {
                "TERM": term,
                "MEOW_TTY": os.ttyname(tty.slave),
                "MEOW_BIN_DIR": str(binary_dir),
                "MEOW_BASE_URL": self.releases.as_uri(),
                "MEOW_NO_EXEC": "1",
            },
            stdin=subprocess.DEVNULL,
        )
        return tty, binary_dir

    def test_keyboard_selects_edition(self):
        for keys, full in ((b"\r", False), (b"\x1b[B\r", True), (b"\x1bOB\x1b[A\r", False)):
            with self.subTest(keys=keys):
                tty, binary_dir = self.start()
                tty.wait_for(b"Esc to cancel")
                tty.send(keys)
                tty.wait()
                self.assertTrue((binary_dir / "meow").is_file())
                self.assertEqual((binary_dir / "meow-panel").is_file(), full)

    def test_escape_and_control_keys_restore_terminal(self):
        for keys in (b"\x1b", b"\x03", b"\x04"):
            with self.subTest(keys=keys):
                tty, binary_dir = self.start()
                tty.wait_for(b"Esc to cancel")
                tty.send(keys)
                tty.wait(130)
                self.assertFalse(binary_dir.exists())

    def test_signals_restore_terminal(self):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=sig):
                tty, binary_dir = self.start()
                tty.wait_for(b"Esc to cancel")
                tty.process.send_signal(sig)
                tty.wait(128 + sig)
                self.assertFalse(binary_dir.exists())

    def test_dumb_terminal_uses_numbered_prompt(self):
        tty, binary_dir = self.start("dumb")
        tty.wait_for(b"Edition [1]")
        tty.send(b"2\n")
        tty.wait()
        self.assertTrue((binary_dir / "meow-panel").is_file())


if __name__ == "__main__":
    unittest.main()
