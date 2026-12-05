"""Tests of life-break.py without a build: `python hosts/legion/life-break-test.py`."""

import datetime
import importlib.util
import os
import pathlib
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

SOURCE = pathlib.Path(__file__).with_name("life-break.py")
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("life_break", SOURCE)
life_break = importlib.util.module_from_spec(spec)
spec.loader.exec_module(life_break)

MINUTE = 60


class Clock:
    """A fake clock that ticks the counter like the service loop does."""

    def __init__(self):
        self.now = 1000
        self.counter = life_break.Counter(self.now)
        self.nudges = []

    def work(self, seconds):
        for _ in range(int(seconds // life_break.TICK_SECS)):
            self.now += life_break.TICK_SECS
            if self.counter.tick(self.now):
                self.nudges.append(self.now - 1000)

    def event(self, name):
        self.counter.event(name, self.now)

    def suspend(self, seconds):
        self.now += seconds
        if self.counter.tick(self.now):
            self.nudges.append(self.now - 1000)


class CounterTest(unittest.TestCase):
    def test_one_nudge_after_55_minutes(self):
        clock = Clock()
        clock.work(54 * MINUTE + 45)
        self.assertEqual(clock.nudges, [])
        clock.work(15)
        self.assertEqual(clock.nudges, [55 * MINUTE])
        clock.work(10 * MINUTE)
        self.assertEqual(len(clock.nudges), 1)

    def test_next_nudge_after_another_55_minutes(self):
        clock = Clock()
        clock.work(110 * MINUTE)
        self.assertEqual(clock.nudges, [55 * MINUTE, 110 * MINUTE])

    def test_idle_resets_and_counts_nothing(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.event("idle")
        clock.work(120 * MINUTE)
        self.assertEqual(clock.nudges, [])
        clock.event("active")
        clock.work(54 * MINUTE)
        self.assertEqual(clock.nudges, [])
        clock.work(MINUTE)
        self.assertEqual(len(clock.nudges), 1)

    def test_long_suspend_resets(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.suspend(8 * 60 * MINUTE)
        clock.work(54 * MINUTE)
        self.assertEqual(clock.nudges, [])

    def test_suspend_of_exactly_five_minutes_resets(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.suspend(5 * MINUTE)
        self.assertEqual(clock.counter.active, 0)

    def test_short_gap_counts(self):
        clock = Clock()
        clock.work(52 * MINUTE)
        clock.suspend(4 * MINUTE)
        self.assertEqual(len(clock.nudges), 1)


class PauseTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        patch = mock.patch.dict(os.environ, {"XDG_STATE_HOME": directory.name})
        patch.start()
        self.addCleanup(patch.stop)

    def test_pause_ends_at_the_next_4am(self):
        for now, end in [
            ((2026, 12, 5, 11, 0), (2026, 12, 6, 4, 0)),
            ((2026, 12, 5, 23, 30), (2026, 12, 6, 4, 0)),
            ((2026, 12, 6, 0, 30), (2026, 12, 6, 4, 0)),
            ((2026, 12, 6, 4, 0), (2026, 12, 7, 4, 0)),
        ]:
            self.assertEqual(life_break.next_day_start(datetime.datetime(*now)), datetime.datetime(*end))

    def test_pause_and_resume(self):
        now = datetime.datetime.now()
        self.assertIsNone(life_break.paused_until(now))
        life_break.main(["pause"])
        until = life_break.paused_until(now)
        self.assertEqual(until, life_break.next_day_start(now))
        self.assertIsNone(life_break.paused_until(until))
        life_break.main(["resume"])
        self.assertIsNone(life_break.paused_until(now))

    def test_broken_pause_file_is_no_pause(self):
        path = life_break.pause_file()
        path.parent.mkdir(parents=True)
        for text in ["", "tomorrow", "2999-01-01T00:00:00+00:00"]:
            path.write_text(text)
            self.assertIsNone(life_break.paused_until(datetime.datetime.now()))


# Stands in for swayidle: runs the given idle/resume commands the way it does (sh -c, inherited stdout).
FAKE_SWAYIDLE = """#!{python}
import subprocess, sys, time
args = sys.argv[1:]
idle_cmd = args[args.index("timeout") + 2]
resume_cmd = args[args.index("resume") + 1]
for step in {script!r}:
    if step == "idle":
        subprocess.run(["sh", "-c", idle_cmd])
    elif step == "active":
        subprocess.run(["sh", "-c", resume_cmd])
    elif step == "exit":
        sys.exit(0)
    else:
        time.sleep(step)
"""


class ServiceTest(unittest.TestCase):
    """The real process with fake swayidle and notify-send, limit 2 s and idle 8 s (real time)."""

    def run_service(self, script, pause=False):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            sent = root / "sent"
            fakes = {
                "swayidle": FAKE_SWAYIDLE.format(python=sys.executable, script=script),
                "notify-send": f'#!/bin/sh\nprintf "%s\\n" "$@" >> {sent}\n',
            }
            for name, text in fakes.items():
                (root / name).write_text(text)
                (root / name).chmod(0o755)
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", XDG_STATE_HOME=str(root / "state"))
            base = [sys.executable, "-B", str(SOURCE)]
            if pause:
                subprocess.run(base + ["pause"], env=env, check=True, capture_output=True)
            started = time.monotonic()
            done = subprocess.run(base + ["run", "--limit", "2", "--idle", "8"], env=env, capture_output=True, text=True, timeout=60)
            took = time.monotonic() - started
            return done, sent.read_text().splitlines() if sent.exists() else [], took

    def test_nudge_is_sent_and_activity_is_not_printed(self):
        done, sent, _ = self.run_service([3.5, "exit"])
        self.assertEqual(sent, ["--app-name=life-break", "Перерыв: встань на 1-2 минуты"])
        self.assertEqual(done.stdout, "")
        self.assertEqual(done.stderr, "life-break: swayidle exited\n")
        self.assertEqual(done.returncode, 1)  # so systemd restarts it

    def test_idle_holds_the_nudge_back(self):
        _, sent, took = self.run_service(["idle", 4, "active", 0.5, "exit"])
        self.assertGreater(took, 4)
        self.assertEqual(sent, [])

    def test_pause_silences(self):
        _, sent, _ = self.run_service([3.5, "exit"], pause=True)
        self.assertEqual(sent, [])

    def test_stop_is_clean_and_takes_swayidle_along(self):
        for stop in (signal.SIGTERM, signal.SIGINT):
            with tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                (root / "swayidle").write_text(f'#!/bin/sh\necho $$ > {root}/pid\necho idle\nexec sleep 30\n')
                (root / "swayidle").chmod(0o755)
                env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", XDG_STATE_HOME=str(root))
                service = subprocess.Popen(
                    [sys.executable, "-B", str(SOURCE), "run", "--verbose"], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE
                )
                self.assertIn(b"idle: count reset", service.stdout.readline())
                child = int((root / "pid").read_text())
                service.send_signal(stop)
                _, errors = service.communicate(timeout=10)
                self.assertEqual((service.returncode, errors), (0, b""))
                self.assertRaises(ProcessLookupError, os.kill, child, 0)


if __name__ == "__main__":
    unittest.main()
