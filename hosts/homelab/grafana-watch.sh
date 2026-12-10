# grafana-watch: dead-man's switch for the VPN alert pipeline (ok-grafana-hz-1). One run per call, every 5 minutes from the timer.
#
# Checks, from homelab, over the public HTTPS endpoint:
#   1. /api/health answers 200 with database ok                       (no token needed)
#   2. rule hb-heartbeat: health ok, state firing, evaluated < 15 min  (needs the read token)
#   3. contact point fed-heartbeat: last delivery < 4h45m, no error;   (needs the read token)
#      a zero time (Grafana restarted) counts as unknown and alarms only after 4h45m unknown;
#      any fed-* integration whose last attempt (< 1 h) failed
# A problem has to be seen on CONFIRM runs in a row (3 = 15 min) before the homelab bot writes; then at most once per 6 h while
# it lasts, and once more when it clears. Rule uid, contact point name and the 4 h repeat come from fleet-state
# grafana/heartbeat-alerts.nix and grafana/alerting-notifications.nix.
#
# Environment: GRAFANA_URL; STATE_DIRECTORY; TELEGRAM_TOKEN and TELEGRAM_CHAT_ID unless DRY_RUN=1 (then messages go to stdout
# as "SEND: ..."); optional $CREDENTIALS_DIRECTORY/grafana-token; NOW (epoch seconds) and CONFIRM only for tests.
set -euo pipefail

now=${NOW:-$(date +%s)}
confirm=${CONFIRM:-3}
remind=21600
state=$STATE_DIRECTORY
token_file=""
if [ -n "${CREDENTIALS_DIRECTORY:-}" ] && [ -s "$CREDENTIALS_DIRECTORY/grafana-token" ]; then
  token_file=$CREDENTIALS_DIRECTORY/grafana-token
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

problems=()

# get <path> <outfile>: prints the HTTP code (000 when the request failed). The token goes through curl's config on stdin,
# never through argv.
get() {
  local code
  code=$(
    {
      if [ -n "$token_file" ]; then printf 'header = "Authorization: Bearer %s"\n' "$(cat "$token_file")"; fi
    } | curl -sS --max-time 20 -K - -o "$2" -w '%{http_code}' "$GRAFANA_URL$1" 2>/dev/null
  ) || true
  printf '%s' "${code:-000}"
}

# age_of <timestamp>: seconds since an RFC 3339 time; a huge number for an empty or zero time.
age_of() {
  local t
  case "$1" in "" | null | 0001-*) echo 999999999; return ;; esac
  t=$(date -d "$1" +%s 2>/dev/null) || { echo 999999999; return; }
  echo $((now - t))
}

# Grafana's notifier errors may quote the Telegram URL with its bot token: cut it out, and keep the text short.
clean() { sed -E 's#bot[0-9]+:[A-Za-z0-9_-]+#bot<скрыто>#g' | tr '\n' ' ' | cut -c1-200; }

code=$(get /api/health "$tmp/health")
if [ "$code" != 200 ] || ! jq -e '.database == "ok"' "$tmp/health" >/dev/null 2>&1; then
  problems+=("Grafana не отвечает: /api/health, код $code")
elif [ -n "$token_file" ]; then
  code=$(get '/api/prometheus/grafana/api/v1/rules?rule_uid=hb-heartbeat' "$tmp/rules")
  if [ "$code" != 200 ]; then
    problems+=("список правил Grafana недоступен: код $code")
  else
    rule=$(jq -c 'first(.data.groups[]?.rules[]? | select(.uid == "hb-heartbeat")) // empty' "$tmp/rules")
    if [ -z "$rule" ]; then
      problems+=("правила пульса hb-heartbeat нет в Grafana")
    else
      health=$(jq -r '.health // ""' <<<"$rule")
      rstate=$(jq -r '.state // ""' <<<"$rule")
      age=$(age_of "$(jq -r '.lastEvaluation // ""' <<<"$rule")")
      if [ "$health" != ok ]; then
        problems+=("правило пульса не считается: $(jq -r '.lastError // "ошибка"' <<<"$rule" | clean)")
      fi
      if [ "$age" -gt 900 ]; then problems+=("правило пульса не считалось $((age / 60)) мин"); fi
      if [ "$rstate" != firing ]; then problems+=("правило пульса не горит (состояние $rstate)"); fi
    fi
  fi

  code=$(get /api/alertmanager/grafana/config/api/v1/receivers "$tmp/receivers")
  if [ "$code" != 200 ]; then
    problems+=("состояние отправки Grafana недоступно: код $code")
  else
    hb=$(jq -c 'first(.[]? | select(.name == "fed-heartbeat") | .integrations[]?) // empty' "$tmp/receivers")
    if [ -z "$hb" ]; then
      problems+=("точки отправки пульса fed-heartbeat нет в Grafana")
    else
      at=$(jq -r '.lastNotifyAttempt // ""' <<<"$hb")
      err=$(jq -r '.lastNotifyAttemptError // ""' <<<"$hb")
      if [ -n "$err" ]; then
        problems+=("Telegram не принял пульс: $(clean <<<"$err")")
      fi
      case "$at" in
        "" | null | 0001-*)
          # Unknown, not stale: Grafana keeps the last attempt in memory only, so a restart or an alerting config apply
          # zeroes it, while the notification log (restored from the database) holds the next heartbeat for up to 4 h.
          # Alarm only when it stays unknown past the same 4h45m, counted from the first run that saw it unknown.
          since=$(cat "$state/hb-unknown-since" 2>/dev/null || true)
          if [ -z "$since" ]; then
            since=$now
            echo "$now" >"$state/hb-unknown-since"
          fi
          if [ $((now - since)) -gt 17100 ]; then
            problems+=("пульс не отправлялся $(((now - since) / 3600)) ч: после перезапуска Grafana ни одной отправки")
          fi
          ;;
        *)
          rm -f "$state/hb-unknown-since"
          age=$(age_of "$at")
          if [ -z "$err" ] && [ "$age" -gt 17100 ]; then
            problems+=("пульс не отправлялся $((age / 3600)) ч")
          fi
          ;;
      esac
    fi
    # Real alerts: an integration whose last attempt, within the hour, failed.
    while IFS=$'\t' read -r name at err; do
      [ -n "$name" ] || continue
      [ "$(age_of "$at")" -le 3600 ] || continue
      problems+=("$name: последняя отправка не прошла: $(clean <<<"$err")")
    done < <(jq -r '.[]? | select(.name | startswith("fed-")) | select(.name != "fed-heartbeat") | .name as $n
                    | .integrations[]? | select((.lastNotifyAttemptError // "") != "")
                    | [$n, (.lastNotifyAttempt // ""), .lastNotifyAttemptError] | @tsv' "$tmp/receivers")
  fi
fi

send() {
  if [ "${DRY_RUN:-0}" = 1 ]; then
    printf 'SEND: %s\n' "$1"
    return
  fi
  printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "$TELEGRAM_TOKEN" |
    curl -sSf --max-time 20 -o /dev/null -K - --data-urlencode "chat_id=$TELEGRAM_CHAT_ID" --data-urlencode "text=$1"
}

fails=$(cat "$state/fails" 2>/dev/null || echo 0)
alerted=$(cat "$state/alerted" 2>/dev/null || true)

if [ ${#problems[@]} -gt 0 ]; then
  fails=$((fails + 1))
  echo "$fails" >"$state/fails"
  printf 'problem (%s in a row):' "$fails"; printf ' [%s]' "${problems[@]}"; echo
  if [ "$fails" -ge "$confirm" ] && { [ -z "$alerted" ] || [ $((now - alerted)) -ge "$remind" ]; }; then
    text="⚠️ Алерты VPN могут молчать: Grafana не проходит проверку уже $((fails * 5)) мин."
    for p in "${problems[@]}"; do text+=$'\n'"• $p"; done
    text+=$'\n'"Проверка с homelab каждые 5 минут; напомню через 6 часов, если не пройдёт."
    send "$text"
    # Written only after the message went out, so a failed send is retried on the next run.
    echo "$now" >"$state/alerted"
  fi
else
  echo 0 >"$state/fails"
  if [ -n "$alerted" ]; then
    if [ -n "$token_file" ]; then
      send "✅ Алерты VPN снова в порядке: Grafana отвечает, пульс доходит."
    else
      # Without the token only /api/health is checked: say no more than that.
      send "✅ Grafana алертов VPN снова отвечает (доставку пульса без токена не проверяю)."
    fi
    rm -f "$state/alerted"
  fi
  echo "ok${token_file:+ (rules and delivery checked)}"
fi
