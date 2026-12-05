#!/usr/bin/env bash
# Tests homelab-watch.sh without a build: a stub curl and a stub notifier, run under `set -euo pipefail` as
# writeShellApplication does. Run: bash hosts/legion/homelab-watch-test.sh
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

# Stub curl: the gateway URL answers $FAKE_GW ("000" = no answer, curl fails); the net URL fails when FAKE_NET=down.
cat >"$tmp/bin/curl" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  if [[ "$a" == "http://gw.test/" ]]; then
    printf '%s' "$FAKE_GW"
    [[ "$FAKE_GW" == 000 ]] && exit 7
    exit 0
  fi
  if [[ "$a" == "http://net.test/" ]]; then
    [[ "$FAKE_NET" == down ]] && exit 6
    exit 0
  fi
done
exit 2
EOF
# Stub notifier: logs its title; fails while FAKE_NOTIFY=fail (no session bus).
cat >"$tmp/bin/notify" <<'EOF'
#!/usr/bin/env bash
[[ "${FAKE_NOTIFY:-ok}" == fail ]] && exit 1
while [[ "$1" == -* ]]; do shift 2; done # -u critical, -a homelab-watch
echo "$1" >>"$NOTIFY_LOG"
EOF
chmod +x "$tmp/bin/curl" "$tmp/bin/notify"

export PATH="$tmp/bin:$PATH" HOMELAB_WATCH_URL=http://gw.test/ HOMELAB_WATCH_NET_URL=http://net.test/ \
  HOMELAB_WATCH_STATE="$tmp/state" HOMELAB_WATCH_NOTIFY="$tmp/bin/notify" NOTIFY_LOG="$tmp/notify.log"
: >"$NOTIFY_LOG"
fails=0
run() { FAKE_GW="$1" FAKE_NET="${2:-up}" bash -euo pipefail "$here/homelab-watch.sh" >/dev/null; }
notes() { wc -l <"$NOTIFY_LOG" | tr -d ' '; }
check() { if [[ "$2" == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'"; fails=$((fails + 1)); fi; }

run 000 down; run 000 down; run 000 down
check "no network on legion is never counted" "$(notes)" 0
run 000; run 000
check "two failures stay silent" "$(notes)" 0
run 000
check "the third failure alerts once" "$(notes)" 1
run 000
check "the fourth failure is silent" "$(notes)" 1
run 404
check "any answer below 500 is recovery, notified once" "$(tail -n1 "$NOTIFY_LOG")" "homelab снова отвечает"
check "recovery clears the state" "$(ls -A "$tmp/state")" ""
run 200
check "up again stays silent" "$(notes)" 2

run 502; run 502
touch -d '-30 min' "$tmp/state/failures"
run 502
check "a count older than 25 minutes starts again" "$(cat "$tmp/state/failures")" 1
echo garbage >"$tmp/state/failures"
run 502
check "a garbage count is read as zero" "$(cat "$tmp/state/failures")" 1

rm -rf "$tmp/state"
: >"$NOTIFY_LOG"
run 000; run 000
FAKE_NOTIFY=fail run 000
check "a notification that failed is not marked sent" "$([[ -e "$tmp/state/alerted" ]] && echo yes || echo no)" no
run 000
check "it is retried on the next run" "$(notes)" 1

if ((fails)); then
  echo "$fails failed"
  exit 1
fi
echo "all passed"
