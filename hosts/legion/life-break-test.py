"""Tests of life-break.py without a build: `python hosts/legion/life-break-test.py`."""

import contextlib
import datetime
import importlib.util
import io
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
            self.suspend(life_break.TICK_SECS)

    def event(self, name):
        self.counter.event(name, self.now)

    def suspend(self, seconds):
        """One tick after `seconds`; a nudge that is due is delivered."""
        self.now += seconds
        if self.counter.tick(self.now):
            self.nudges.append(self.now - 1000)
            self.counter.sent(True)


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

    def test_idle_then_suspend_then_active_starts_from_zero(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.event("away")
        clock.event("idle")
        clock.now += 8 * 60 * MINUTE  # swayidle's lines are read before any tick sees the gap
        clock.event("back")
        clock.event("active")
        clock.work(54 * MINUTE + 45)
        self.assertEqual(clock.nudges, [])
        clock.work(15)
        self.assertEqual(len(clock.nudges), 1)

    def test_long_gap_while_idle_stays_idle(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.event("idle")
        clock.suspend(10 * MINUTE)
        clock.work(60 * MINUTE)
        self.assertTrue(clock.counter.is_idle)
        self.assertEqual((clock.counter.active, clock.nudges), (0, []))

    def test_away_stops_the_count_without_a_reset(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.event("away")
        clock.work(3 * MINUTE)
        clock.event("back")
        clock.work(4 * MINUTE + 45)
        self.assertEqual(clock.nudges, [])
        clock.work(15)
        self.assertEqual(clock.nudges, [58 * MINUTE])

    def test_long_suspend_while_away_resets(self):
        clock = Clock()
        clock.work(50 * MINUTE)
        clock.event("away")
        clock.now += 60 * MINUTE
        clock.event("back")
        self.assertEqual(clock.counter.active, 0)

    def due_when_away(self):
        """The limit is passed between the last tick and `away`."""
        clock = Clock()
        clock.work(54 * MINUTE + 45)
        clock.now += 20
        clock.event("away")
        clock.work(3 * MINUTE)
        self.assertTrue(clock.counter.due)
        self.assertEqual(clock.nudges, [])
        return clock

    def test_due_nudge_waits_for_back(self):
        clock = self.due_when_away()
        clock.event("back")
        clock.suspend(0)
        self.assertEqual(len(clock.nudges), 1)
        clock.work(10 * MINUTE)
        self.assertEqual(len(clock.nudges), 1)

    def test_idle_cancels_a_waiting_nudge(self):
        # swayidle's two resume commands, in either order.
        for resumes in (("back", "active"), ("active", "back")):
            clock = self.due_when_away()
            clock.event("idle")
            clock.work(10 * MINUTE)
            for name in resumes:
                clock.event(name)
                clock.suspend(0)
            clock.work(54 * MINUTE)
            self.assertEqual(clock.nudges, [])
            clock.work(MINUTE)
            self.assertEqual(len(clock.nudges), 1)

    def test_failed_nudge_is_retried_once(self):
        for second in (True, False):
            counter = life_break.Counter(0, limit=30)
            self.assertFalse(counter.tick(15))
            self.assertTrue(counter.tick(30))
            counter.sent(False)
            self.assertTrue(counter.tick(45))
            counter.sent(second)
            self.assertFalse(counter.tick(60))
            self.assertEqual(counter.active, 15)


class PauseTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        patch = mock.patch.dict(os.environ, {"XDG_STATE_HOME": directory.name})
        patch.start()
        self.addCleanup(patch.stop)

    def test_pause_ends_at_the_next_4am_but_lasts_4_hours(self):
        for now, end in [
            ((2026, 12, 5, 11, 0), (2026, 12, 6, 4, 0)),
            ((2026, 12, 5, 23, 30), (2026, 12, 6, 4, 0)),
            ((2026, 12, 6, 0, 0), (2026, 12, 6, 4, 0)),
            ((2026, 12, 6, 0, 30), (2026, 12, 6, 4, 30)),
            ((2026, 12, 6, 3, 59), (2026, 12, 6, 7, 59)),
            ((2026, 12, 6, 4, 0), (2026, 12, 7, 4, 0)),
        ]:
            self.assertEqual(life_break.pause_end(datetime.datetime(*now)), datetime.datetime(*end))

    def test_pause_and_resume(self):
        now = datetime.datetime.now()
        self.assertIsNone(life_break.paused_until(now))
        with contextlib.redirect_stdout(io.StringIO()):
            life_break.main(["pause"])
        until = life_break.paused_until(now)
        self.assertGreaterEqual(until, life_break.pause_end(now))
        self.assertLessEqual(until, life_break.pause_end(datetime.datetime.now()))
        self.assertIsNone(life_break.paused_until(until))
        with contextlib.redirect_stdout(io.StringIO()):
            life_break.main(["resume"])
        self.assertIsNone(life_break.paused_until(now))

    def test_broken_pause_file_is_no_pause(self):
        path = life_break.pause_file()
        path.parent.mkdir(parents=True)
        for text in ["", "tomorrow", "2999-01-01T00:00:00+00:00"]:
            path.write_text(text)
            self.assertIsNone(life_break.paused_until(datetime.datetime.now()))


# Stands in for swayidle: runs the given timeout/resume commands the way it does (sh -c, inherited stdout).
FAKE_SWAYIDLE = """#!{python}
import subprocess, sys, time
args = sys.argv[1:]
first, second = [i for i, arg in enumerate(args) if arg == "timeout"]
commands = dict(away=args[first + 2], back=args[first + 4], idle=args[second + 2], active=args[second + 4])
open(sys.argv[0] + ".args", "w").write("\\n".join(args))
for step in {script!r}:
    if step in commands:
        subprocess.run(["sh", "-c", commands[step]])
    elif step == "exit":
        sys.exit(0)
    else:
        time.sleep(step)
"""


class ServiceTest(unittest.TestCase):
    """The real process with fake swayidle and notify-send; limit 2 s, away 1 s, idle 8 s (real time)."""

    def run_service(self, script, pause=False, notify_status=0):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            sent = root / "sent"
            fakes = {
                "swayidle": FAKE_SWAYIDLE.format(python=sys.executable, script=script),
                "notify-send": f'#!/bin/sh\nprintf "%s\\n" "$@" >> {sent}\nexit {notify_status}\n',
            }
            for name, text in fakes.items():
                (root / name).write_text(text)
                (root / name).chmod(0o755)
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", XDG_STATE_HOME=str(root / "state"))
            base = [sys.executable, "-B", str(SOURCE)]
            if pause:
                subprocess.run(base + ["pause"], env=env, check=True, capture_output=True)
            started = time.monotonic()
            times = ["--limit", "2", "--away", "1", "--idle", "8"]
            done = subprocess.run(base + ["run"] + times, env=env, capture_output=True, text=True, timeout=60)
            took = time.monotonic() - started
            self.swayidle_args = (root / "swayidle.args").read_text().splitlines()
            return done, sent.read_text().splitlines() if sent.exists() else [], took

    def test_nudge_is_sent_and_activity_is_not_printed(self):
        done, sent, _ = self.run_service([3.5, "exit"])
        self.assertEqual(
            sent,
            [
                "--app-name=Break",
                "--icon=material:directions_walk",
                "--transient",
                "Get up and walk",
                "You have been at the computer for 55 minutes",
            ],
        )
        self.assertEqual(
            self.swayidle_args,
            ["-C", "/dev/null", "-w"]
            + ["timeout", "1", "echo away", "resume", "echo back"]
            + ["timeout", "8", "echo idle", "resume", "echo active"],
        )
        self.assertEqual(done.stdout, "")
        self.assertEqual(done.stderr, "life-break: swayidle exited\n")
        self.assertEqual(done.returncode, 1)  # so systemd restarts it

    def test_idle_holds_the_nudge_back(self):
        _, sent, took = self.run_service(["idle", 4, "active", 0.5, "exit"])
        self.assertGreater(took, 4)
        self.assertEqual(sent, [])

    def test_away_counts_nothing_and_back_goes_on(self):
        _, sent, _ = self.run_service(["away", 3.5, "back", 0.5, "exit"])
        self.assertEqual(sent, [])
        _, sent, _ = self.run_service(["away", 3, "back", 3.5, "exit"])
        self.assertEqual(len(sent), 5)  # one call

    def test_failed_notify_is_tried_twice(self):
        done, sent, _ = self.run_service([5, "exit"], notify_status=1)
        self.assertEqual(len(sent), 10)  # two calls
        self.assertEqual(done.stderr.count("notify-send failed"), 2)

    def test_away_must_be_below_idle(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            life_break.main(["run", "--idle", "20"])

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
