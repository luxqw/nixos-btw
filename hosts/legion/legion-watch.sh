# legion-watch: the one model-free watcher that has to run on legion (a user timer, every 10 minutes). Three checks,
# each independent of the others:
# Desktop notices are in English like the desktop itself, Telegram messages in Russian.
#   homelab   does homelab answer? A host cannot report its own death. Up = sshd at its LAN or `home` WireGuard address
#             shows homelab's host key. A failure counts only on the home LAN (the default gateway is the one seen
#             there while homelab answered) or with the `home` tunnel up and internet behind it, so travel is silent.
#             After 3 counted failures: one desktop notification and one Telegram message; recovery: one more of each.
#   disk      /home or /nix nearly full: one desktop notification per mount per day, critical under 5 GB.
#   units     failed systemd user units (nothing else reports them): one desktop notification per unit per day.
# A notification that could not be delivered is not marked sent and is retried on the next run.
# LEGION_WATCH_DRY_RUN=1 prints what would be notified or sent and keeps its state apart from the real one.
# Env overrides (tests, dry runs): LEGION_WATCH_{STATE,NOTIFY,SEND,CURL,IP,KEYSCAN,DF,SYSTEMCTL,TELEGRAM_ENV,
# HOMELAB_KEY}, DISK_LOW_GB, DISK_LOW_NIX_GB. Test: legion-watch-test.sh.
dry="${LEGION_WATCH_DRY_RUN:-0}"
if [[ "$dry" == 1 ]]; then
  state_dir="${LEGION_WATCH_STATE:-${XDG_RUNTIME_DIR:-/tmp}/legion-watch-dry}"
else
  state_dir="${LEGION_WATCH_STATE:-${XDG_STATE_HOME:-$HOME/.local/state}/legion-watch}"
fi
notify="${LEGION_WATCH_NOTIFY:-notify-send}"
send="${LEGION_WATCH_SEND:-statusbot}"
curl_cmd="${LEGION_WATCH_CURL:-curl}"
ip_cmd="${LEGION_WATCH_IP:-ip}"
keyscan="${LEGION_WATCH_KEYSCAN:-ssh-keyscan}"
df_cmd="${LEGION_WATCH_DF:-df}"
systemctl_cmd="${LEGION_WATCH_SYSTEMCTL:-systemctl}"
telegram_env="${LEGION_WATCH_TELEGRAM_ENV:-${TELEGRAM_ENV_DEFAULT:-}}"
homelab_key="${LEGION_WATCH_HOMELAB_KEY:-${HOMELAB_KEY_DEFAULT:-}}"

lan_ip=192.168.1.10
wg_ip=10.100.0.1
wg_if=home
net_url=https://1.1.1.1/cdn-cgi/trace # by address: homelab is the home DNS rewrite, its death must not hide itself
threshold=3
max_age_min=25

say() { echo "legion-watch: $*"; }

# A full disk must neither silence the homelab count nor repeat the disk notice every run: keep state in RAM meanwhile.
if ! { mkdir -p "$state_dir" && echo ok >"$state_dir/.write-test"; } 2>/dev/null; then
  say "state: cannot write $state_dir, using the runtime directory"
  fallback="${XDG_RUNTIME_DIR:-/tmp}/legion-watch"
  mkdir -p "$fallback"
  cp -n "$state_dir/home-gateway" "$fallback/" 2>/dev/null || true
  state_dir="$fallback"
fi

desktop() { # urgency icon title body (icon: a Material Symbols name, drawn by DMS in its own style)
  if [[ "$dry" == 1 ]]; then
    echo "DRY notify-send -u $1: $3 | $4"
    return 0
  fi
  timeout 15 "$notify" -u "$1" -a "System health" -i "material:$2" "$3" "$4"
}

env_value() { # NAME: the value from the secret's KEY=value lines, never printed to the journal
  local line
  while IFS= read -r line || [[ -n "$line" ]]; do
    if [[ "$line" == "$1="* ]]; then
      line="${line#*=}"
      line="${line#[\"\']}"
      printf '%s' "${line%[\"\']}"
      return 0
    fi
  done <"$telegram_env"
}

# Sets token and chat; says why it cannot. Called on every run too: a dead Telegram leg must not wait for an outage.
telegram_secret() {
  if [[ ! -r "$telegram_env" ]]; then
    say "telegram: the secret is not readable"
    return 1
  fi
  token=$(env_value TELEGRAM_TOKEN)
  chat=$(env_value TELEGRAM_CHAT_ID)
  if [[ ! "$token" =~ ^[A-Za-z0-9:_-]+$ || ! "$chat" =~ ^-?[0-9]+$ ]]; then
    say "telegram: token or chat id missing or malformed"
    return 1
  fi
}

# The one place that talks to Telegram: statusbot's formatter and sender, plain curl if it cannot.
telegram() { # level(crit|ok) what where next
  if [[ "$dry" == 1 ]]; then
    echo "DRY telegram $1: $2 | $3 | $4"
    return 0
  fi
  local token chat head text silent=false loud=()
  if [[ "$1" == crit ]]; then loud=(--loud); fi # homelab is down: this one makes a sound at night too
  telegram_secret || return 1
  if TELEGRAM_TOKEN="$token" TELEGRAM_CHAT_ID="$chat" timeout 60 \
    "$send" send --level "$1" --what "$2" --where "$3" --next "$4" "${loud[@]}" >/dev/null 2>&1; then
    return 0
  fi
  say "telegram: statusbot send failed, trying curl"
  if [[ "$1" == ok ]]; then head="✅ Снова в порядке" silent=true; else head="🔴 Сбой"; fi
  text="$head · $2"$'\n'"▸ $3"
  if [[ -n "$4" ]]; then text+=$'\n'"Дальше: $4"; fi
  # The token goes through stdin (-K -), never argv.
  printf 'url = "https://api.telegram.org/bot%s/sendMessage"\ndata-urlencode = "chat_id=%s"\n' "$token" "$chat" |
    "$curl_cmd" -sS -f -o /dev/null --max-time 30 -K - -d "disable_notification=$silent" --data-urlencode "text=$text" 2>/dev/null
}

# ── homelab ───────────────────────────────────────────────────────────────

homelab_answers() { # address
  "$keyscan" -T 5 -t ed25519 "$1" 2>/dev/null | awk '{print $2 " " $3}' | grep -qxF "$homelab_key"
}

gateway_macs() { # [dev]: the MAC of each default gateway (of that device only, if given)
  local gw dev
  while read -r gw dev; do
    [[ -n "$gw" && (-z "${1:-}" || "$dev" == "$1") ]] || continue
    # any packet to the gateway fills the neighbour table
    "$curl_cmd" -s -o /dev/null --max-time 2 "http://$gw/" 2>/dev/null || true
    "$ip_cmd" -4 neigh show "$gw" dev "$dev" 2>/dev/null |
      awk '{for (i = 1; i < NF; i++) if ($i == "lladdr") print $(i + 1)}'
  done < <("$ip_cmd" -4 route show default 2>/dev/null |
    awk '{gw = dev = ""; for (i = 1; i < NF; i++) { if ($i == "via") gw = $(i + 1); if ($i == "dev") dev = $(i + 1) }; print gw, dev}')
}

homelab_up() { # prints nothing; on an answer at the LAN address, remembers that network's gateway
  local route dev
  route=$("$ip_cmd" -4 route get "$lan_ip" 2>/dev/null | head -n 1) || route=""
  # only a directly attached LAN counts as "seen at home", not an address reached through a router or tunnel
  if [[ -n "$route" && "$route" != *" via "* && "$route" != *" dev $wg_if "* ]] && homelab_answers "$lan_ip"; then
    dev=$(awk '{for (i = 1; i < NF; i++) if ($i == "dev") print $(i + 1)}' <<<"$route")
    local macs
    macs=$(gateway_macs "$dev")
    macs="${macs%%$'\n'*}"
    if [[ -n "$macs" && "$(cat "$state_dir/home-gateway" 2>/dev/null || true)" != "$macs" ]]; then
      echo "$macs" >"$state_dir/home-gateway"
    fi
    return 0
  fi
  homelab_answers "$wg_ip"
}

counted_from() { # prints why a failure counts here (LAN or tunnel); fails when it must not count
  local home_mac macs
  home_mac=$(cat "$state_dir/home-gateway" 2>/dev/null || true)
  # Collected first: `gateway_macs | grep -q` fails under pipefail when a second default route follows the match.
  macs=$(gateway_macs || true)
  if [[ -n "$home_mac" ]] && grep -qxF "$home_mac" <<<"$macs"; then
    echo "из домашней сети"
  elif "$ip_cmd" link show dev "$wg_if" >/dev/null 2>&1 &&
    "$curl_cmd" -sS -o /dev/null --max-time 10 "$net_url" 2>/dev/null; then
    echo "через домашний туннель"
  else
    return 1
  fi
}

check_homelab() {
  local count_file="$state_dir/homelab-failures" alert_desktop="$state_dir/homelab-alerted-desktop"
  local alert_telegram="$state_dir/homelab-alerted-telegram" from prev=0 count fact next checks hint
  if [[ -z "$homelab_key" ]]; then
    say "homelab: no expected host key, cannot check"
    return 1
  fi
  if homelab_up; then
    if [[ -e "$alert_desktop" ]] && desktop normal check_circle "homelab is back" "It answers again."; then
      rm -f "$alert_desktop"
    fi
    if [[ -e "$alert_telegram" ]] && telegram ok "homelab отвечает" "homelab — снова виден с legion" ""; then
      rm -f "$alert_telegram"
    fi
    rm -f "$count_file"
    return 0
  fi
  if ! from=$(counted_from); then
    say "homelab: not reachable, not counted (not on the home LAN, no working home tunnel)"
    return 0
  fi
  if [[ -n "$(find "$count_file" -mmin "-$max_age_min" 2>/dev/null)" ]]; then
    prev=$(cat "$count_file" 2>/dev/null || true)
    [[ "$prev" =~ ^[0-9]+$ ]] || prev=0
  fi
  count=$((prev + 1))
  echo "$count" >"$count_file"
  say "homelab: no answer $from, failure $count"
  ((count >= threshold)) || return 0
  fact="не отвечает $count проверки подряд (~$((count * 10)) мин) $from"
  next="Проверь питание и сеть homelab."
  checks="$count checks in a row (~$((count * 10)) min)" hint="Check its power and network."
  # The tunnel interface exists even when a foreign network drops WireGuard or the home uplink is down.
  if [[ "$from" == *туннель* ]]; then
    next="Проверь homelab и домашний интернет; чужая сеть могла закрыть WireGuard."
    hint="Checked through the home tunnel: also check the home internet, or this network blocks WireGuard."
  fi
  if [[ ! -e "$alert_desktop" ]] &&
    desktop critical dns "homelab is not responding" "No answer to $checks. $hint"; then
    touch "$alert_desktop"
  fi
  if [[ ! -e "$alert_telegram" ]] &&
    telegram crit "homelab не отвечает" "homelab — $fact" "$next"; then
    touch "$alert_telegram"
  fi
  return 0
}

# ── disk ──────────────────────────────────────────────────────────────────

check_disk() {
  local spec mount min avail stamp today free urgency rc=0
  today=$(date +%F)
  for spec in "/home:${DISK_LOW_GB:-15}" "/nix:${DISK_LOW_NIX_GB:-10}"; do
    mount="${spec%:*}"
    min="${spec##*:}"
    avail=$("$df_cmd" -B1 --output=avail "$mount" 2>/dev/null | tail -n 1 | tr -d ' ') || avail=""
    if [[ ! "$avail" =~ ^[0-9]+$ ]]; then
      say "disk: cannot read free space of $mount"
      rc=1
      continue
    fi
    ((avail < min * 1073741824)) || continue
    stamp="$state_dir/disk-low-${mount#/}"
    [[ "$(cat "$stamp" 2>/dev/null || true)" != "$today" ]] || continue
    free=$(LC_ALL=C awk -v a="$avail" 'BEGIN { printf "%.1f", a / 1073741824 }')
    say "disk: $mount has $free GB free (< $min GB)"
    urgency=normal
    ((avail >= 5 * 1073741824)) || urgency=critical
    if desktop "$urgency" hard_drive "$mount is almost full" "$free GB left. Ask an agent what can be deleted."; then
      echo "$today" >"$stamp"
    fi
  done
  return "$rc"
}

# ── units ─────────────────────────────────────────────────────────────────

check_units() {
  local out unit name today stamp
  if ! out=$("$systemctl_cmd" --user list-units --state=failed --plain --no-legend --full 2>/dev/null); then
    say "units: cannot list the user units"
    return 1
  fi
  today=$(date +%F)
  mkdir -p "$state_dir/units"
  find "$state_dir/units" -type f -mtime +2 -delete
  # -r: autostart unit names contain backslashes. legion-watch reports its own trouble in its journal.
  # run-* and *.scope are throwaway units of agents (systemd-run, a T3 session): whoever started them sees the result.
  while read -r unit _ _ _ name; do
    [[ -n "$unit" && "$unit" != legion-watch.service && "$unit" != run-* && "$unit" != *.scope ]] || continue
    say "units: $unit failed"
    stamp="$state_dir/units/$unit"
    [[ "$(cat "$stamp" 2>/dev/null || true)" != "$today" ]] || continue
    if desktop normal error "${name:-$unit} failed" "Ask an agent to check $unit."; then
      echo "$today" >"$stamp"
    fi
  done <<<"$out"
}

failed=0
check_homelab || failed=1 # first: a slow desktop must not eat the run's time limit
(telegram_secret) || failed=1
check_disk || failed=1
check_units || failed=1
exit "$failed"
