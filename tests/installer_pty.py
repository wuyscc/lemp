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
import shlex
import shutil
import signal
import struct
import subprocess
import sys
import tarfile
import tempfile
import termios
import time
import unittest


ROOT = Path(__file__).resolve().parents[1]


def bootstrap_preflight(work):
    host = work / "host"
    (host / "etc").mkdir(parents=True)
    (host / "etc/os-release").write_text('ID=debian\nVERSION_ID="12"\n')
    stubs = work / "preflight-stubs"
    stubs.mkdir()
    for command, body in {
        "uname": '[ "$1" != "-s" ] || { echo Linux; exit; }; exec ' + shlex.quote(shutil.which("uname")) + ' "$@"',
        "systemctl": '[ "$1" = show ]',
        "dpkg-query": "exit 0",
        "ss": "exit 0",
    }.items():
        script = stubs / command
        script.write_text(f"#!/bin/sh\n{body}\n")
        script.chmod(0o755)
    return {"MEOW_PREFLIGHT_ROOT": str(host), "PATH": str(stubs) + os.pathsep + os.environ["PATH"]}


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

    def wait_for(self, marker, start=0):
        deadline = time.monotonic() + 5
        while marker not in self.output[start:]:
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


class SetupTranscript(unittest.TestCase):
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
            {"MEOW_TEST_INSTALL_TRANSCRIPT": mode, "NO_COLOR": "1"},
        )
        return tty

    def select_setup(self, tty, edition=b"2", mode=b"1"):
        tty.wait_for(b"Which edition would you like to install?")
        tty.send(edition + b"\n")
        tty.wait_for(b"How would you like to set up this server?")
        tty.send(mode + b"\n")

    def test_simple_cli_review_and_cancel(self):
        tty = self.start("setup", columns=40, rows=10)
        self.select_setup(tty)
        tty.wait_for(b"1) Install now")
        self.assertIn(b"Edition: CLI only", tty.output)
        self.assertNotIn(b"Edit stack settings", tty.output)
        self.assertNotIn(b"Edit PHP", tty.output)
        tty.send(b"2\n")
        tty.wait_for(b"Installation cancelled")
        self.assertNotIn(b"\x1b[?1049h", tty.output)
        tty.wait()

    def test_review_defaults_to_cancel_and_keeps_mode_in_scrollback(self):
        tty = self.start("setup")
        self.select_setup(tty)
        tty.wait_for(b"1) Install now")
        self.assertIn(b"Default PHP for new sites: 8.4", tty.output)
        tty.wait_for(b"Choose [2]")
        tty.send(b"\n")
        tty.wait_for(b"Installation cancelled")
        self.assertIn(b"How would you like to set up this server?", tty.output)
        tty.wait()

    def open_php_checkboxes(self):
        tty = self.start("setup")
        self.select_setup(tty, mode=b"2")
        tty.wait_for(b"Which PHP versions should be shown?")
        tty.send(b"\n")
        tty.wait_for(b"Space toggle")
        self.assertIn(b"[x] 8.4", tty.output)
        self.assertIn(b"[ ] 8.3", tty.output)
        return tty

    def test_php_checkboxes_update_the_stack_review(self):
        tty = self.open_php_checkboxes()
        tty.send(b" \r")
        tty.wait_for(b"Select at least one option")
        tty.send(b" \x1b[B \r")
        tty.wait_for(b"2) 8.3")
        tty.send(b"2\n")
        tty.wait_for(b"PHP versions: 8.3, 8.4")
        start = len(tty.output)
        tty.send(b"3\n")
        tty.wait_for(b"Which PHP versions should be shown?", start)
        tty.send(b"\n")
        tty.wait_for(b"Space toggle", start)
        self.assertIn(b"[x] 8.4", tty.output[start:])
        self.assertIn(b"[x] 8.3", tty.output[start:])
        tty.send(b"\r")
        tty.wait_for(b"Default PHP for new sites", start)
        tty.send(b"\n")
        tty.wait_for(b"PHP versions: 8.3, 8.4", start)
        tty.send(b"2\n")
        tty.wait_for(b"Installation cancelled")
        self.assertIn(b"Default PHP for new sites: 8.3", tty.output)
        self.assertEqual(tty.output.count(b"Review installation"), 2)
        tty.wait()

    def test_escape_from_php_checkboxes_restores_terminal(self):
        tty = self.open_php_checkboxes()
        tty.send(b"\x1b")
        tty.wait_for(b"Installation cancelled")
        tty.wait()

    def test_panel_password_can_be_left_empty_in_the_installer(self):
        tty = self.start("setup")
        self.select_setup(tty, edition=b"", mode=b"")
        tty.wait_for(b"Control panel domain")
        tty.send(b"panel.example.com\n2\noperator\n")
        tty.wait_for(b"press Enter to generate")
        tty.send(b"\n")
        tty.wait_for(b"Panel admin: operator (generate and show after setup)")
        tty.send(b"2\n")
        tty.wait_for(b"Installation cancelled")
        self.assertNotIn(b"Confirm panel admin password", tty.output)
        tty.wait()

    @unittest.skipUnless(
        sys.platform == "linux" and os.geteuid() == 0 and shutil.which("sudo") and shutil.which("script"),
        "requires root, sudo and util-linux script",
    )
    def test_sudo_pipeline_accepts_setup_choice(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        release = Path(work.name)
        arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(os.uname().machine)
        if arch is None:
            self.skipTest("unsupported installer architecture")
        archive = release / f"meowlemp-cli-linux-{arch}.tar.gz"
        with tarfile.open(archive, "w:gz") as output:
            output.add(self.driver, arcname="meow")
        checksum = hashlib.sha256(archive.read_bytes()).hexdigest()
        archive.with_suffix(".gz.sha256").write_text(f"{checksum}  {archive.name}\n")
        sudo = shlex.join([
            "sudo", "-n", f"MEOW_BIN_DIR={release / 'bin'}", f"MEOW_BASE_URL={release.as_uri()}",
            *(f"{key}={value}" for key, value in bootstrap_preflight(release).items()),
            "MEOW_TEST_INSTALL_TRANSCRIPT=setup", "NO_COLOR=1",
            "sh", "-s", "--", "-test.run", "^TestInstallTerminalDriver$",
        ])
        # script supplies the controlling terminal that sudo uses for its PTY.
        tty = Terminal(self)
        tty.start(["script", "-qec", f"cat {shlex.quote(str(ROOT / 'install.sh'))} | {sudo}", "/dev/null"])
        tty.wait_for(b"How would you like to set up this server?")
        tty.send(b"1\n")
        tty.wait_for(b"1) Install now")
        tty.send(b"\x03")
        tty.wait_for(b"Installation cancelled")
        tty.wait()

    def test_password_input_is_hidden_and_interrupt_restores_echo(self):
        tty = self.start("secret")
        tty.wait_for(b"Panel password")
        deadline = time.monotonic() + 2
        while tty.settings()[3] & termios.ECHO:
            self.assertLess(time.monotonic(), deadline, "password prompt left echo enabled")
            time.sleep(0.01)
        tty.send(b"private-pty-password\n")
        tty.wait_for(b"Confirm password")
        tty.process.send_signal(signal.SIGINT)
        tty.wait_for(b"Password entry cancelled")
        self.assertNotIn(b"private-pty-password", tty.output)
        tty.wait()

    def test_inline_progress_reaches_optional_work_and_waits_for_cancel(self):
        tty = self.start("progress")
        tty.wait_for(b"Waiting for the certificate")
        tty.wait_for(b"Finalizing the core stack\r\n")
        tty.process.send_signal(signal.SIGINT)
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

    def start(self, term="xterm", existing=False, edition="", no_exec="1"):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        tty = Terminal(self)
        binary_dir = Path(work.name) / "bin"
        if existing:
            binary_dir.mkdir()
            (binary_dir / "meow-panel").touch()
        tty.start(
            ["sh", ROOT / "install.sh"],
            {
                **bootstrap_preflight(Path(work.name)),
                "TERM": term,
                "MEOW_TTY": os.ttyname(tty.slave),
                "MEOW_EDITION": edition,
                "MEOW_BIN_DIR": str(binary_dir),
                "MEOW_BASE_URL": self.releases.as_uri(),
                "MEOW_NO_EXEC": no_exec,
            },
            stdin=subprocess.DEVNULL,
        )
        return tty, binary_dir

    def test_tty_fresh_install_downloads_cli_without_a_prompt(self):
        for term in ("xterm", "dumb"):
            with self.subTest(term=term):
                tty, binary_dir = self.start(term)
                tty.wait_for(b"Installed")
                tty.wait()
                self.assertTrue((binary_dir / "meow").is_file())
                self.assertFalse((binary_dir / "meow-panel").exists())

    def test_interactive_bootstrap_defaults_to_panel_and_accepts_cli(self):
        for answer, panel in ((b"", True), (b"2", False)):
            with self.subTest(answer=answer):
                tty, binary_dir = self.start(no_exec="0")
                tty.wait_for(b"Install Meow edition")
                tty.send(answer + b"\n")
                tty.wait()
                self.assertTrue((binary_dir / "meow").is_file())
                self.assertEqual((binary_dir / "meow-panel").exists(), panel)

    def test_tty_rerun_detects_full_and_accepts_an_override(self):
        for edition, expected in (("", b"full"), ("cli", b"cli")):
            with self.subTest(edition=edition):
                tty, binary_dir = self.start(existing=True, edition=edition)
                tty.wait_for(b"Downloading meow " + expected)
                tty.wait()
                self.assertTrue((binary_dir / "meow-panel").exists())


if __name__ == "__main__":
    unittest.main()
