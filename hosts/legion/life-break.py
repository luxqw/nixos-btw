"""life-break: one desktop notification after 55 minutes of continuous activity.

swayidle (ext-idle-notify) reports "idle" after 5 minutes without input and
"active" on the next input; either one starts the count over, and so does a
gap in the ticks that long (suspend). Short pauses count as activity. Nothing
about the activity is stored or logged; the only file is the pause.

An idle inhibitor (a playing video, a call that holds one) keeps the compositor
from reporting idle, so that time counts as activity.
"""

import argparse
import datetime
import os
import pathlib
import selectors
import signal
import subprocess
import sys
import time

MESSAGE = "Перерыв: встань на 1-2 минуты"
LIMIT_SECS = 55 * 60
IDLE_SECS = 5 * 60
TICK_SECS = 15
# A pause ends here: a computer day runs past midnight.
DAY_STARTS_HOUR = 4


class Counter:
    """The state logic; every `now` is in seconds on a clock that runs in suspend."""

    def __init__(self, now, limit=LIMIT_SECS, idle=IDLE_SECS):
        self.limit = limit
        self.idle_after = idle
        self.is_idle = False
        self.active = 0
        self.last = now

    def event(self, name, now):
        """`idle` or `active` from swayidle: a natural break begins or ends."""
        self.is_idle = name == "idle"
        self.active = 0
        self.last = now

    def tick(self, now):
        """Account the time since the last call; True when a nudge is due."""
        elapsed, self.last = now - self.last, now
        if elapsed >= self.idle_after:  # suspended or frozen: that was a break
            self.active = 0
            return False
        if self.is_idle:
            return False
        self.active += elapsed
        if self.active < self.limit:
            return False
        self.active = 0
        return True


def pause_file():
    state = os.environ.get("XDG_STATE_HOME") or os.path.expanduser("~/.local/state")
    return pathlib.Path(state, "life-break", "paused-until")


def next_day_start(now):
    start = now.replace(hour=DAY_STARTS_HOUR, minute=0, second=0, microsecond=0)
    return start if start > now else start + datetime.timedelta(days=1)


def paused_until(now):
    """The end of the running pause as a datetime, or None."""
    try:
        until = datetime.datetime.fromisoformat(pause_file().read_text().strip())
        return until if now < until else None
    except (OSError, ValueError, TypeError):
        return None


def notify():
    try:
        subprocess.run(["notify-send", "--app-name=life-break", MESSAGE], check=True, timeout=10)
    except (OSError, subprocess.SubprocessError) as error:
        print(f"life-break: notify-send failed: {error}", file=sys.stderr, flush=True)


def boottime():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


def run(limit, idle, verbose):
    def say(text):
        if verbose:  # by hand only; the service stays silent
            print(f"life-break: {text}", flush=True)

    for stop in (signal.SIGTERM, signal.SIGINT):  # a stop, or Ctrl-C of a check by hand
        signal.signal(stop, lambda *_: sys.exit(0))
    # -w keeps the two commands in order; -C /dev/null ignores a user's swayidle config.
    watcher = subprocess.Popen(
        ["swayidle", "-C", "/dev/null", "-w", "timeout", str(idle), "echo idle", "resume", "echo active"],
        stdout=subprocess.PIPE,
    )
    try:
        counter = Counter(boottime(), limit, idle)
        selector = selectors.DefaultSelector()
        selector.register(watcher.stdout, selectors.EVENT_READ)
        pending = b""
        while True:
            if selector.select(timeout=min(TICK_SECS, idle / 4)):
                chunk = os.read(watcher.stdout.fileno(), 4096)
                if not chunk:
                    print("life-break: swayidle exited", file=sys.stderr, flush=True)
                    return 1
                *lines, pending = (pending + chunk).split(b"\n")
                for line in lines:
                    name = line.decode(errors="replace")
                    if name in ("idle", "active"):
                        counter.event(name, boottime())
                        say(f"{name}: count reset")
            if counter.tick(boottime()):
                if paused_until(datetime.datetime.now()):
                    say("limit reached, paused")
                else:
                    say("limit reached, notifying")
                    notify()
            elif not counter.is_idle:
                say(f"counted {counter.active:.0f}s of {limit}s")
    finally:
        watcher.terminate()
        watcher.wait()


def pause():
    until = next_day_start(datetime.datetime.now())
    path = pause_file()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(until.isoformat() + "\n")
    print(f"life-break: paused until {until:%Y-%m-%d %H:%M}")
    return 0


def resume():
    pause_file().unlink(missing_ok=True)
    print("life-break: on")
    return 0


def status():
    until = paused_until(datetime.datetime.now())
    print(f"life-break: paused until {until:%Y-%m-%d %H:%M}" if until else "life-break: on")
    return 0


def positive(text):
    value = int(text)
    if value <= 0:
        raise argparse.ArgumentTypeError("must be above zero")
    return value


def main(argv=None):
    parser = argparse.ArgumentParser(prog="life-break", description="Desk-break nudge.")
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("pause", help="no nudges until tomorrow (04:00)")
    commands.add_parser("resume", help="end the pause")
    commands.add_parser("status", help="show whether a pause is running")
    runner = commands.add_parser("run", help="the service; with short times, a check by hand")
    runner.add_argument("--limit", type=positive, default=LIMIT_SECS, help="active seconds before a nudge")
    runner.add_argument("--idle", type=positive, default=IDLE_SECS, help="idle seconds that reset the count")
    runner.add_argument("--verbose", action="store_true", help="print the count to this terminal")
    args = parser.parse_args(argv)
    if args.command == "run":
        return run(args.limit, args.idle, args.verbose)
    return {"pause": pause, "resume": resume, "status": status}[args.command]()


if __name__ == "__main__":
    sys.exit(main())
