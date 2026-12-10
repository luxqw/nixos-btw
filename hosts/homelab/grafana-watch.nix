# Dead-man's switch for the VPN alert pipeline (vpn alerts-audit, ticket 14). Every 5 minutes ./grafana-watch.sh checks the
# fleet Grafana (ok-grafana-hz-1) from here over its public HTTPS endpoint and, when it stays broken for 15 minutes, writes to
# the homelab Telegram chat through the homelab bot (age.secrets.telegram): a path that does not depend on that Grafana or its
# bot. Remove the import in configuration.nix and this file to go back, or set services.grafana-watch.enable = false.
#
# Without secrets/homelab/grafana-watch-token.age it checks /api/health only (Grafana up, database ok). With it (a Viewer
# service-account token of that Grafana) it also checks that the always-firing rule hb-heartbeat is evaluated and that its
# contact point fed-heartbeat delivered to Telegram within 4h45m, and reports any fed-* contact point whose last send failed.
#
# The test (system.checks) runs the script against a local fake Grafana for each case; it is built with the system.
{
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.services.grafana-watch;
  tokenEnabled = builtins.pathExists ../../secrets/homelab/grafana-watch-token.age;

  watch = pkgs.writeShellApplication {
    name = "grafana-watch";
    runtimeInputs = with pkgs; [bash coreutils curl jq gnused];
    text = builtins.readFile ./grafana-watch.sh;
  };

  test = pkgs.runCommand "grafana-watch-test" {nativeBuildInputs = with pkgs; [busybox jq coreutils];} ''
    set -euo pipefail
    export NOW=1765368000 CONFIRM=3 DRY_RUN=1 GRAFANA_URL=http://127.0.0.1:18089
    ts() { date -u -d "@$((NOW - $1))" +%Y-%m-%dT%H:%M:%S.123456789Z; }
    www=$PWD/www; api=$www/api
    mkdir -p "$api/prometheus/grafana/api/v1" "$api/alertmanager/grafana/config/api/v1" cred
    echo fake > cred/grafana-token
    good() {
      echo '{"database":"ok","version":"13.1.3"}' > "$api/health"
      jq -n --arg t "$(ts 60)" '{status:"success",data:{groups:[{name:"heartbeat",rules:[
        {uid:"hb-heartbeat",name:"Пульс алертов",health:"ok",state:"firing",lastEvaluation:$t}]}]}}' \
        > "$api/prometheus/grafana/api/v1/rules"
      jq -n --arg t "$(ts 3600)" '[{name:"fed-heartbeat",integrations:[{name:"telegram",lastNotifyAttempt:$t,lastNotifyAttemptError:""}]},
        {name:"fed-beda",integrations:[{name:"telegram",lastNotifyAttempt:"0001-01-01T00:00:00.000Z",lastNotifyAttemptError:""}]}]' \
        > "$api/alertmanager/grafana/config/api/v1/receivers"
    }
    busybox httpd -p 127.0.0.1:18089 -h "$www"
    for _ in $(seq 50); do busybox wget -q -O /dev/null "$GRAFANA_URL/api/health" 2>/dev/null && break; sleep 0.1; done

    # run <case>: one watcher run with a fresh or kept state; output in out.<case>
    n=0
    run() { n=$((n + 1)); STATE_DIRECTORY=$PWD/state CREDENTIALS_DIRECTORY=$PWD/cred ${lib.getExe watch} > "out.$n" 2>&1 || { cat "out.$n"; exit 1; }; cat "out.$n"; }
    sends() { grep -c '^SEND:' "out.$n" || true; }
    fresh() { rm -rf state; mkdir state; }
    expect() { [ "$(sends)" = "$1" ] || { echo "FAIL case $n: expected $1 sends"; exit 1; }; }

    # 1. healthy: three runs, nothing sent
    echo "== healthy"; fresh; good
    run; expect 0; run; expect 0; run; expect 0

    # 2. Grafana gone: silent for two runs, one alert on the third, quiet on the fourth, recovery when back
    echo "== grafana down"; fresh; rm "$api/health"
    run; expect 0; run; expect 0; run; expect 1; grep -q 'Grafana не отвечает' "out.$n"; run; expect 0
    good; run; expect 1; grep -q 'снова в порядке' "out.$n"; run; expect 0

    # 3. heartbeat not delivered for 5 h
    echo "== stale heartbeat"; fresh; good
    jq --arg t "$(ts 18000)" '.[0].integrations[0].lastNotifyAttempt = $t' "$api/alertmanager/grafana/config/api/v1/receivers" > r.json
    cp r.json "$api/alertmanager/grafana/config/api/v1/receivers"
    run; run; run; expect 1; grep -q 'пульс не отправлялся 5 ч' "out.$n"

    # 4. rule stopped evaluating and errors
    echo "== rule error"; fresh; good
    jq --arg t "$(ts 1800)" '.data.groups[0].rules[0] += {health:"error",state:"inactive",lastEvaluation:$t,lastError:"vm down"}' \
      "$api/prometheus/grafana/api/v1/rules" > r.json
    cp r.json "$api/prometheus/grafana/api/v1/rules"
    run; run; run; expect 1; grep -q 'не считается: vm down' "out.$n"; grep -q 'не считалось 30 мин' "out.$n"

    # 5. a real contact point failed 10 min ago; the bot token in the error is cut out
    echo "== failed send"; fresh; good
    jq --arg t "$(ts 600)" '.[1].integrations[0] += {lastNotifyAttempt:$t,lastNotifyAttemptError:"Post \"https://api.telegram.org/bot123456:AAbb-cc_DD/sendMessage\": timeout"}' \
      "$api/alertmanager/grafana/config/api/v1/receivers" > r.json
    cp r.json "$api/alertmanager/grafana/config/api/v1/receivers"
    run; run; run; expect 1; grep -q 'fed-beda: последняя отправка не прошла' "out.$n"
    if grep -q 'AAbb' "out.$n"; then echo "FAIL: token leaked"; exit 1; fi

    # 6. no token: health only, the broken rule is not looked at
    echo "== no token"; fresh; good; cp r.json "$api/alertmanager/grafana/config/api/v1/receivers"; rm cred/grafana-token
    run; run; run; expect 0

    # 7. no token, Grafana down and back: the recovery says only what was checked
    echo "== no token recovery"; fresh; rm "$api/health"
    run; run; run; expect 1; good; run; expect 1; grep -q 'снова отвечает' "out.$n"
    if grep -q 'пульс доходит' "out.$n"; then echo "FAIL: token-less recovery claims the heartbeat"; exit 1; fi

    # 8. Grafana restarted: a zero heartbeat time is unknown, quiet up to 4h45m, then one alert; a real time clears it
    echo "== heartbeat unknown after restart"; fresh; good; echo fake > cred/grafana-token
    jq '.[0].integrations[0].lastNotifyAttempt = "0001-01-01T00:00:00.000Z"' "$api/alertmanager/grafana/config/api/v1/receivers" > r.json
    zero() { good; cp r.json "$api/alertmanager/grafana/config/api/v1/receivers"; }
    zero; run; run; run; expect 0; [ -s state/hb-unknown-since ]
    NOW=$((NOW + 16800)); zero; run; run; run; expect 0
    NOW=$((NOW + 1200)); zero; run; run; run; expect 1; grep -q 'пульс не отправлялся 5 ч: после перезапуска Grafana' "out.$n"
    good; run; expect 1; grep -q 'пульс доходит' "out.$n"; [ ! -e state/hb-unknown-since ]

    echo ok > "$out"
  '';
in {
  options.services.grafana-watch.enable = lib.mkOption {
    type = lib.types.bool;
    default = true;
    description = "Check the VPN alerting Grafana every 5 minutes and tell the homelab Telegram chat when it stays broken.";
  };

  config = lib.mkIf cfg.enable {
    system.checks = [test];

    systemd.services.grafana-watch = {
      description = "Dead-man's switch for the VPN alerting Grafana";
      after = ["network-online.target"];
      wants = ["network-online.target"];
      environment.GRAFANA_URL = "https://grafana.cherpala.me";
      serviceConfig = {
        Type = "oneshot";
        TimeoutStartSec = "2min";
        ExecStart = lib.getExe watch;
        # TELEGRAM_TOKEN and TELEGRAM_CHAT_ID; read by systemd, the unit itself cannot read the file.
        EnvironmentFile = config.age.secrets.telegram.path;
        LoadCredential = lib.optional tokenEnabled "grafana-token:${config.age.secrets.grafana-watch-token.path}";
        # fails (runs in a row with a problem), alerted (time of the last message) and hb-unknown-since (first run that saw
        # a zero heartbeat time after a Grafana restart).
        StateDirectory = "grafana-watch";
        StateDirectoryMode = "0700";
        UMask = "0077";

        DynamicUser = true;
        NoNewPrivileges = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        ProtectProc = "invisible";
        InaccessiblePaths = ["-${config.age.secretsDir}" "-${config.age.secretsMountPoint}"];
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        CapabilityBoundingSet = "";
        RestrictAddressFamilies = ["AF_INET" "AF_INET6" "AF_UNIX"];
        SystemCallFilter = ["@system-service"];
      };
    };

    systemd.timers.grafana-watch = {
      wantedBy = ["timers.target"];
      timerConfig.OnCalendar = "*:0/5";
    };

    age.secrets.grafana-watch-token = lib.mkIf tokenEnabled {file = ../../secrets/homelab/grafana-watch-token.age;};
  };
}
