# homelab-watch: notice from legion that homelab (or its uplink) is down, since every other alert path runs on homelab.
# Run by a user timer every 10 minutes. Up = the public gateway URL answers with any HTTP status below 500 (a 404 from
# the gateway still proves homelab and its uplink are alive). A failed probe counts only while legion itself has network
# (a second probe to an outside host, by name so a broken resolver is not blamed on homelab, answers); without network
# nothing is counted or reported. After 3 consecutive counted failures: one desktop notification; recovery: one more,
# and the count resets. A count older than 25 minutes (a suspend in between) starts again at zero.
# The URL is the Tailscale Funnel name (legion has no tailscale): with `public.funnel = false` on homelab
# (dispatcher-1d.nix) this script reports homelab down forever, so turn the timer off with it.
# A notification that could not be shown (no session bus: greeter, logout) is not marked sent and is retried next run.
# Env overrides (tests): HOMELAB_WATCH_URL, HOMELAB_WATCH_NET_URL, HOMELAB_WATCH_STATE, HOMELAB_WATCH_NOTIFY.
url="${HOMELAB_WATCH_URL:-https://homelab.tail9d9e5b.ts.net/}"
net_url="${HOMELAB_WATCH_NET_URL:-https://one.one.one.one/cdn-cgi/trace}"
state_dir="${HOMELAB_WATCH_STATE:-${XDG_STATE_HOME:-$HOME/.local/state}/homelab-watch}"
notify="${HOMELAB_WATCH_NOTIFY:-notify-send}"
threshold=3
max_age_min=25

mkdir -p "$state_dir"
count_file="$state_dir/failures"
alerted_file="$state_dir/alerted"

code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 "$url" 2>/dev/null || true)
if [[ "$code" =~ ^[1-4][0-9][0-9]$ ]]; then
  if [[ -e "$alerted_file" ]]; then
    if "$notify" -a homelab-watch "homelab снова отвечает" "Шлюз dispatcher доступен (HTTP $code)."; then
      rm -f "$alerted_file"
    fi
  fi
  rm -f "$count_file"
  exit 0
fi

if ! curl -sS -o /dev/null --max-time 10 "$net_url" 2>/dev/null; then
  echo "homelab-watch: no network on legion, not counted (gateway answer: ${code:-none})"
  exit 0
fi

prev=0
if [[ -n "$(find "$count_file" -mmin "-$max_age_min" 2>/dev/null)" ]]; then
  prev=$(cat "$count_file" 2>/dev/null || true)
  [[ "$prev" =~ ^[0-9]+$ ]] || prev=0
fi
count=$((prev + 1))
echo "$count" >"$count_file"
echo "homelab-watch: gateway down (answer: ${code:-none}), failure $count"
if ((count >= threshold)) && [[ ! -e "$alerted_file" ]]; then
  if "$notify" -u critical -a homelab-watch "homelab не отвечает" \
    "Шлюз dispatcher молчит уже $count проверки подряд (~$((count * 10)) мин). Алерты в Telegram сейчас не придут: проверь homelab."; then
    touch "$alerted_file"
  fi
fi
