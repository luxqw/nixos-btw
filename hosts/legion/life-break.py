"""life-break: one desktop notification after 55 minutes of continuous activity.

swayidle (ext-idle-notify) reports "away" after 1 minute without input and
"back" on the next input; in between nothing is counted and a due nudge waits.
After 5 minutes it reports "idle", and "active" on the next input; either one
starts the count over (dropping a waiting nudge), and so does a gap in the ticks
that long (suspend). The minute before "away" counts as activity. Nothing about
the activity is stored or logged; the only file is the pause.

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

LIMIT_SECS = 55 * 60
TITLE = "Get up and walk"
MESSAGE = f"You have been at the computer for {LIMIT_SECS // 60} minutes"
AWAY_SECS = 60
IDLE_SECS = 5 * 60
TICK_SECS = 15
# A pause ends here: a computer day runs past midnight.
DAY_STARTS_HOUR = 4
# ... but a pause never lasts less than this.
PAUSE_MIN = datetime.timedelta(hours=4)
# What swayidle prints, and what a check by hand is told about it.
EVENTS = {"away": "count stopped", "back": "input again", "idle": "count reset", "active": "count reset"}


class Counter:
    """The state logic; every `now` is in seconds on a clock that runs in suspend."""

    def __init__(self, now, limit=LIMIT_SECS, idle=IDLE_SECS):
        self.limit = limit
        self.idle_after = idle
        self.is_away = False
        self.is_idle = False
        self.last = now
        self.reset()

    def reset(self):
        self.active = 0
        self.due = False  # the limit is reached and the nudge not yet dealt with
        self.retried = False

    def account(self, now):
        """Add the time since the last call, by the state it was spent in."""
        elapsed, self.last = now - self.last, now
        if elapsed >= self.idle_after:  # suspended or frozen: that was a break
            self.reset()
        elif not (self.is_away or self.is_idle or self.due):
            self.active += elapsed
            self.due = self.active >= self.limit

    def event(self, name, now):
        """From swayidle: `away`/`back` around a pause, `idle`/`active` around a break."""
        self.account(now)
        if name in ("away", "back"):
            self.is_away = name == "away"
        else:
            self.is_idle = name == "idle"
            self.reset()

    def tick(self, now):
        """Account the time since the last call; True when a nudge is to be sent now."""
        self.account(now)
        return self.due and not (self.is_away or self.is_idle)

    def sent(self, ok):
        """Start over after a nudge; a first failure leaves it due for one more tick."""
        if ok or self.retried:
            self.reset()
        else:
            self.retried = True


def pause_file():
    state = os.environ.get("XDG_STATE_HOME") or os.path.expanduser("~/.local/state")
    return pathlib.Path(state, "life-break", "paused-until")


def next_day_start(now):
    start = now.replace(hour=DAY_STARTS_HOUR, minute=0, second=0, microsecond=0)
    return start if start > now else start + datetime.timedelta(days=1)


def pause_end(now):
    return max(next_day_start(now), now + PAUSE_MIN)


def paused_until(now):
    """The end of the running pause as a datetime, or None."""
    try:
        until = datetime.datetime.fromisoformat(pause_file().read_text().strip())
        return until if now < until else None
    except (OSError, ValueError, TypeError):
        return None


def notify():
    """Send the nudge; False if notify-send failed."""
    # Transient: a popup only, so repeats do not pile up in the notification centre. (--replace-id would not do: the
    # server picks the ids, and replacing a notification it still holds shows no new popup.)
    # `material:` names are drawn by DMS in its own icon font and theme colour.
    command = ["notify-send", "--app-name=Break", "--icon=material:directions_walk", "--transient", TITLE, MESSAGE]
    try:
        subprocess.run(command, check=True, timeout=10)
    except (OSError, subprocess.SubprocessError) as error:
        print(f"life-break: notify-send failed: {error}", file=sys.stderr, flush=True)
        return False
    return True


def boottime():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


def run(limit, away, idle, verbose):
    def say(text):
        if verbose:  # by hand only; the service stays silent
            print(f"life-break: {text}", flush=True)

    for stop in (signal.SIGTERM, signal.SIGINT):  # a stop, or Ctrl-C of a check by hand
        signal.signal(stop, lambda *_: sys.exit(0))
    # -w keeps the commands in order; -C /dev/null ignores a user's swayidle config.
    command = ["swayidle", "-C", "/dev/null", "-w"]
    for seconds, begin, end in ((away, "away", "back"), (idle, "idle", "active")):
        command += ["timeout", str(seconds), f"echo {begin}", "resume", f"echo {end}"]
    watcher = subprocess.Popen(command, stdout=subprocess.PIPE)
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
                    if name in EVENTS:
                        counter.event(name, boottime())
                        say(f"{name}: {EVENTS[name]}")
            if counter.tick(boottime()):
                if paused_until(datetime.datetime.now()):
                    say("limit reached, paused")
                    counter.sent(True)
                else:
                    say("limit reached, notifying")
                    counter.sent(notify())
            elif counter.due:
                say("limit reached, waiting for input")
            elif not (counter.is_away or counter.is_idle):
                say(f"counted {counter.active:.0f}s of {limit}s")
    finally:
        watcher.terminate()
        watcher.wait()


def pause():
    until = pause_end(datetime.datetime.now())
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
    commands.add_parser("pause", help="no nudges until the next 04:00, at least 4 hours")
    commands.add_parser("resume", help="end the pause")
    commands.add_parser("status", help="show whether a pause is running")
    runner = commands.add_parser("run", help="the service; with short times, a check by hand")
    runner.add_argument("--limit", type=positive, default=LIMIT_SECS, help="active seconds before a nudge")
    runner.add_argument("--away", type=positive, default=AWAY_SECS, help="idle seconds that stop the count")
    runner.add_argument("--idle", type=positive, default=IDLE_SECS, help="idle seconds that reset the count")
    runner.add_argument("--verbose", action="store_true", help="print the count to this terminal")
    args = parser.parse_args(argv)
    if args.command == "run":
        if args.away >= args.idle:
            parser.error("--away must be below --idle")
        return run(args.limit, args.away, args.idle, args.verbose)
    return {"pause": pause, "resume": resume, "status": status}[args.command]()


if __name__ == "__main__":
    sys.exit(main())
