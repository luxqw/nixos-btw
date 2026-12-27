#!/usr/bin/env bash
# Tests legion-watch.sh without a build: stubs for ssh-keyscan, ip, curl, df, notify-send,
# systemctl and statusbot, run under `set -euo pipefail` as writeShellApplication does.
# Run: bash hosts/legion/legion-watch-test.sh
# shellcheck disable=SC2016 # the stubs' bodies are written out unexpanded on purpose
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

stub() { # name: body on stdin
  { echo '#!/usr/bin/env bash' && cat; } >"$tmp/bin/$1"
  chmod +x "$tmp/bin/$1"
}
# FAKE_UP: the addresses whose sshd shows homelab's key. FAKE_KEY_OTHER: an address that shows another key.
stub keyscan <<'EOF'
addr="${!#}"
[[ " ${FAKE_UP:-} " == *" $addr "* ]] && echo "$addr ssh-ed25519 HOMELAB"
[[ "${FAKE_KEY_OTHER:-}" == "$addr" ]] && echo "$addr ssh-ed25519 OTHER"
exit 0
EOF
# FAKE_GW_MAC: the default gateway's MAC ("none" = no network). FAKE_WG=up: the home tunnel exists.
stub ip <<'EOF'
case "$*" in
  "-4 route show default") [[ "$FAKE_GW_MAC" == none ]] || echo "default via 192.168.1.1 dev wlan0 proto dhcp"
    [[ -z "${FAKE_TWO_ROUTES:-}" ]] || echo "default via 192.168.1.1 dev eno1 proto dhcp" ;;
  "-4 neigh show 192.168.1.1 dev wlan0" | "-4 neigh show 192.168.1.1 dev eno1") echo "192.168.1.1 lladdr $FAKE_GW_MAC REACHABLE" ;;
  "-4 route get 192.168.1.10")
    if [[ -n "${FAKE_ROUTED:-}" ]]; then echo "192.168.1.10 via 192.168.1.1 dev wlan0"; else echo "192.168.1.10 dev wlan0"; fi ;;
  "link show dev home") [[ "${FAKE_WG:-down}" == up ]] ;;
  *) exit 1 ;;
esac
EOF
# curl: the outside probe fails when FAKE_NET=down; a Telegram send (-K -) logs the text and fails on FAKE_TG=fail.
stub curl <<'EOF'
for a in "$@"; do
  if [[ "$a" == -K ]]; then
    cat >/dev/null
    [[ " $* " == *" disable_notification=${FAKE_WANT_SILENT:-false} "* ]] || echo "wrong sound" >>"$TG_LOG"
    [[ "${FAKE_TG:-ok}" == fail ]] && exit 22
    printf 'curl %s\n' "${!#}" | tr '\n' ' ' >>"$TG_LOG"
    echo >>"$TG_LOG"
    exit 0
  fi
  [[ "$a" == https://1.1.1.1/* && "${FAKE_NET:-up}" == down ]] && exit 7
done
exit 0
EOF
# statusbot: FAKE_SEND=missing (the default) is today's binary, which knows no `send`.
stub statusbot <<'EOF'
[[ "${FAKE_SEND:-missing}" == ok ]] || exit 1
echo "statusbot $TELEGRAM_TOKEN $TELEGRAM_CHAT_ID $*" >>"$TG_LOG"
EOF
stub notify <<'EOF'
[[ "${FAKE_NOTIFY:-ok}" == fail ]] && exit 1
while [[ "$1" == -* ]]; do shift 2; done # -u <urgency>, -a <app>, -i <icon>
echo "$1 | $2" >>"$NOTIFY_LOG"
EOF
stub df <<'EOF'
case "${!#}" in
  /home) echo Avail; echo $((${FAKE_HOME_GB:-100} * 1073741824)) ;;
  /nix) echo Avail; echo $((${FAKE_NIX_GB:-100} * 1073741824)) ;;
esac
EOF
# systemctl: FAKE_FAILED: the failed user units ("broken" = systemctl itself fails).
stub systemctl <<'EOF'
[[ "$1 $2" == "--user list-units" ]] || exit 1
[[ "${FAKE_FAILED:-}" == broken ]] && exit 1
for u in ${FAKE_FAILED:-}; do printf '%s loaded failed failed Some description\n' "$u"; done
EOF

printf 'TELEGRAM_TOKEN="123:abc_DEF"\nTELEGRAM_CHAT_ID=-42\n' >"$tmp/telegram.env"
export LEGION_WATCH_STATE="$tmp/state" LEGION_WATCH_NOTIFY="$tmp/bin/notify" LEGION_WATCH_SEND="$tmp/bin/statusbot" \
  LEGION_WATCH_CURL="$tmp/bin/curl" LEGION_WATCH_IP="$tmp/bin/ip" LEGION_WATCH_KEYSCAN="$tmp/bin/keyscan" \
  LEGION_WATCH_DF="$tmp/bin/df" LEGION_WATCH_SYSTEMCTL="$tmp/bin/systemctl" LEGION_WATCH_TELEGRAM_ENV="$tmp/telegram.env" \
  LEGION_WATCH_HOMELAB_KEY="ssh-ed25519 HOMELAB" NOTIFY_LOG="$tmp/notify.log" TG_LOG="$tmp/tg.log"

fails=0
home=aa:aa away=bb:bb
run() { bash -euo pipefail "$here/legion-watch.sh" >"$tmp/out"; }
up() { FAKE_GW_MAC=$home FAKE_UP=192.168.1.10 FAKE_WANT_SILENT=true run; }
down() { FAKE_GW_MAC=$home run; }
notes() { wc -l <"$NOTIFY_LOG" | tr -d ' '; }
sent() { wc -l <"$TG_LOG" | tr -d ' '; }
reset() {
  rm -rf "$tmp/state"
  : >"$NOTIFY_LOG"
  : >"$TG_LOG"
}
check() {
  if [[ "$2" == "$3" ]]; then echo "ok   $1"; else
    echo "FAIL $1: got '$2', want '$3'"
    fails=$((fails + 1))
  fi
}
has() { if grep -qF -- "$2" "$1"; then echo yes; else echo no; fi; }

echo "── homelab"
reset
down
down
down
check "never seen at home, no tunnel: not counted" "$(notes)/$(sent)" 0/0
reset
up
check "up at home: silent, gateway remembered" "$(notes)/$(sent)/$(cat "$tmp/state/home-gateway")" "0/0/$home"
down
down
check "two failures stay silent" "$(notes)/$(sent)" 0/0
down
check "the third failure: one desktop, one Telegram" "$(notes)/$(sent)" 1/1
check "without statusbot send, curl carries the text" "$(has "$TG_LOG" "curl text=🔴 Failure · homelab does not answer")" yes
down
check "the fourth failure is silent" "$(notes)/$(sent)" 1/1
up
check "recovery: one more of each" "$(notes)/$(sent)/$(has "$TG_LOG" "✅ Back to normal")" 2/2/yes
up
check "up again stays silent" "$(notes)/$(sent)" 2/2

reset
up
for _ in 1 2 3 4; do FAKE_GW_MAC=$away run; done
check "away (another gateway, no tunnel): silent" "$(notes)/$(sent)" 0/0
for _ in 1 2 3 4; do FAKE_GW_MAC=none run; done
check "no network: silent" "$(notes)/$(sent)" 0/0
for _ in 1 2 3 4; do FAKE_GW_MAC=$away FAKE_WG=up FAKE_NET=down run; done
check "tunnel up but no internet: silent" "$(notes)/$(sent)" 0/0
for _ in 1 2 3; do FAKE_GW_MAC=$away FAKE_WG=up run; done
check "tunnel up with internet: counted" "$(notes)/$(sent)/$(has "$NOTIFY_LOG" "through the home tunnel")" 1/1/yes
reset
for _ in 1 2 3 4; do FAKE_GW_MAC=$away FAKE_WG=up FAKE_UP=10.100.0.1 run; done
check "answering through the tunnel is up" "$(notes)/$(sent)" 0/0

reset
up
FAKE_GW_MAC=$away FAKE_KEY_OTHER=192.168.1.10 run
check "a foreign box at the LAN address is not learned as home" "$(cat "$tmp/state/home-gateway")" "$home"
FAKE_GW_MAC=$away FAKE_UP=192.168.1.10 FAKE_ROUTED=1 run
check "an address reached through a router is not learned as home" "$(cat "$tmp/state/home-gateway")" "$home"

reset
up
for _ in 1 2 3; do FAKE_TWO_ROUTES=1 down; done
check "Ethernet and Wi-Fi at once at home: counted" "$(notes)/$(sent)" 1/1

reset
up
rc=0
LEGION_WATCH_TELEGRAM_ENV="$tmp/missing" up || rc=$?
check "an unreadable secret fails a healthy run" "$rc/$(has "$tmp/out" "the secret is not readable")" 1/yes

reset
up
FAKE_SEND=ok down
FAKE_SEND=ok down
FAKE_SEND=ok down
check "statusbot send carries it when it can" \
  "$(cat "$TG_LOG" | cut -d' ' -f1-6)" "statusbot 123:abc_DEF -42 send --level crit"
check "homelab down is loud at night too" "$(grep -c -- ' --loud$' "$TG_LOG")" 1
FAKE_SEND=ok up
check "its recovery is not" "$(sent)/$(tail -n 1 "$TG_LOG" | grep -c -- --loud || true)" 2/0

reset
up
down
down
FAKE_NOTIFY=fail FAKE_TG=fail down
check "nothing delivered: nothing marked sent" "$(find "$tmp/state" -name 'homelab-alerted-*' | wc -l)" 0
FAKE_TG=fail down
check "desktop delivered, Telegram still owed" "$(notes)/$(sent)" 1/0
down
check "Telegram retried alone" "$(notes)/$(sent)" 1/1

reset
up
down
down
touch -d '-30 min' "$tmp/state/homelab-failures"
down
check "a count older than 25 minutes starts again" "$(cat "$tmp/state/homelab-failures")" 1
check "the token is never printed" "$(has "$tmp/out" "123:abc")" no

echo "── disk"
reset
up
check "enough space: silent" "$(notes)" 0
FAKE_HOME_GB=14 up
check "/home under 15 GB notifies" "$(notes)/$(has "$NOTIFY_LOG" "/home is almost full | 14.0 GB left")" 1/yes
FAKE_HOME_GB=3 up
check "once per day per mount" "$(notes)" 1
FAKE_HOME_GB=3 FAKE_NIX_GB=9 up
check "the other mount has its own notice" "$(notes)/$(has "$NOTIFY_LOG" "/nix is almost full")" 2/yes
echo 2000-01-01 >"$tmp/state/disk-low-home"
FAKE_HOME_GB=3 up
check "the next day it notifies again" "$(notes)" 3
check "disk goes to the desktop only" "$(sent)" 0
reset
FAKE_NOTIFY=fail FAKE_NIX_GB=9 up
FAKE_NIX_GB=9 up
check "a failed notice is retried" "$(notes)" 1

echo "── units"
reset
up
check "nothing failed: silent" "$(notes)/$(has "$tmp/out" "units:")" 0/no
FAKE_FAILED='a.service app-x\x2dy.service' up
check "one notice per failed unit" "$(notes)/$(has "$NOTIFY_LOG" "Some description failed | Ask an agent to check a.service.")" 2/yes
check "a backslash in the name survives" "$(has "$NOTIFY_LOG" 'check app-x\x2dy.service.')" yes
FAKE_FAILED='a.service app-x\x2dy.service' up
check "the same units: silent the rest of the day" "$(notes)" 2
echo 2000-01-01 >"$tmp/state/units/a.service"
FAKE_FAILED=a.service up
check "the next day it notifies again" "$(notes)" 3
FAKE_FAILED=legion-watch.service up
check "its own failure is not reported" "$(notes)" 3
FAKE_FAILED="run-p1-i2.service t3code-claude-0a.scope" up
check "throwaway units are not reported" "$(notes)" 3
check "units go to the desktop only" "$(sent)" 0
reset
FAKE_NOTIFY=fail FAKE_FAILED=a.service up
FAKE_FAILED=a.service up
check "a failed notice is retried" "$(notes)" 1
rc=0
FAKE_FAILED=broken up || rc=$?
check "a systemctl that fails fails the run" "$rc" 1

echo "── dry run"
reset
up
dry() { LEGION_WATCH_DRY_RUN=1 FAKE_GW_MAC=$home run; }
FAKE_UP=192.168.1.10 dry
cp "$tmp/out" "$tmp/silent"
check "dry run, all fine: prints nothing" "$(wc -c <"$tmp/silent" | tr -d ' ')" 0
dry
dry
FAKE_HOME_GB=3 FAKE_FAILED=a.service dry
sed 's/^/     | /' "$tmp/out"
check "dry run shows disk" "$(has "$tmp/out" "DRY notify-send -u critical: /home is almost full")" yes
check "dry run shows units" "$(has "$tmp/out" "DRY notify-send -u normal: Some description failed")" yes
check "dry run shows homelab" "$(has "$tmp/out" "DRY telegram crit: homelab does not answer")" yes
check "dry run delivers nothing" "$(notes)/$(sent)" 0/0

if ((fails)); then
  echo "$fails failed"
  exit 1
fi
echo "all passed"
