# Everything on this host that tells the owner's Telegram chat about a failure, in one shape (statusbot/send.go):
#  - every system service: a top-level drop-in gives all of them OnFailure=notify-telegram@<unit>, so no unit has to ask,
#    and takes exit code 143 as a clean stop: some programs answer SIGTERM with it, and every restart would be a failure;
#  - Gatus: the `custom` provider with the same wording (alerts are built by gatus-alert.nix);
#  - no-clean-shutdown, at boot: the previous run ended in a power cut or a hang;
#  - `statusbot check`, daily: what no failure event reports (disks, SMART, stale backups, hand-placed units).
# Not covered by the drop-in: user units, and units that keep out below.
{
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.services.telegram-notify;
  statusbot = import ./statusbot-package.nix {inherit pkgs;};
  dropIn = "10-notify.conf";

  # An empty file of the same name in a more specific directory masks the global drop-in (systemd.unit(5)). A dependency
  # cannot be reset from the unit file itself.
  globalOnFailure = pkgs.runCommand "global-on-failure" {} ''
    d=$out/etc/systemd/system
    mkdir -p $d/service.d
    printf '[Unit]\nOnFailure=notify-telegram@%%N.service\n\n[Service]\nSuccessExitStatus=143\n' > $d/service.d/${dropIn}
    for u in ${lib.escapeShellArgs (["notify-telegram@"] ++ cfg.exclude)}; do
      mkdir -p "$d/$u.service.d"
      touch "$d/$u.service.d/${dropIn}"
    done
  '';
in {
  options.services.telegram-notify = {
    exclude = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [];
      description = "Services (without `.service`) whose failure is not reported by the global OnFailure, because something else tells it.";
    };
    names = lib.mkOption {
      type = lib.types.attrsOf lib.types.str;
      default = {};
      description = "Short Russian name of a service (without `.service`; `x@` for every instance of x) for the owner's messages. Without one the systemd description is used.";
    };
    apiBase = lib.mkOption {
      type = lib.types.str;
      default = "https://api.telegram.org";
      description = "Root of the Telegram Bot API (the VM test points it at a fake).";
    };
  };

  config = {
    systemd.packages = [globalOnFailure];
    # systemd 262 skips the kernel coredump socket when the kernel lacks its flags, and this unit bound to it then "fails" on
    # every start of any other unit. Core dumps still work the old way.
    services.telegram-notify.exclude = ["systemd-coredump-register"];

    # Read as «Сбой · <name>» and «Снова в порядке · <name>», so a noun. Units of nixos-private are named there.
    services.telegram-notify.names = {
      "acme-order-renew-rakhmatullin.dev" = "обновление сертификата сайтов";
      "acme-rakhmatullin.dev" = "сертификат сайтов";
      adguardhome = "AdGuard, домашний DNS";
      backup-vaultwarden = "бэкап паролей (Vaultwarden)";
      beszel-agent = "сбор нагрузки сервера (Beszel)";
      beszel-hub = "графики нагрузки (Beszel)";
      btrbk-local = "локальные снимки дисков";
      caddy = "вход на все сайты homelab (Caddy)";
      "container@pumpkin" = "сервер Minecraft";
      firefly-iii-cron = "ежедневная задача Firefly";
      firefly-iii-setup = "подготовка Firefly";
      flaresolverr = "обход защиты сайтов для поиска торрентов";
      forgejo = "Forgejo, домашний git";
      forgejo-dump = "бэкап Forgejo";
      gatus = "проверка сайтов (Gatus)";
      harmonia = "кэш сборок nix";
      homemusic-build = "сборка HomeMusic";
      homepage-dashboard = "домашняя страница";
      immich-machine-learning = "распознавание фото (Immich)";
      immich-public-proxy = "публичные ссылки на фото";
      immich-server = "фото (Immich)";
      influxdb2 = "база здоровья дисков (InfluxDB)";
      jackett = "поиск торрентов (Jackett)";
      jackett-indexers = "настройка поиска торрентов (Jackett)";
      jellyfin = "фильмы (Jellyfin)";
      karakeep-browser = "браузер закладок (Karakeep)";
      karakeep-web = "закладки (Karakeep)";
      karakeep-workers = "обработка закладок (Karakeep)";
      meilisearch = "поиск по закладкам (Meilisearch)";
      navidrome = "музыка (Navidrome)";
      nftables = "файрвол";
      nh-clean = "очистка старых сборок nix";
      nix-gc = "очистка хранилища nix";
      nix-optimise = "сжатие хранилища nix";
      no-clean-shutdown = "проверка прошлого выключения";
      opencloud = "облако файлов (OpenCloud)";
      paperless-consumer = "приём документов (Paperless)";
      paperless-exporter = "выгрузка документов (Paperless)";
      paperless-scheduler = "расписание Paperless";
      paperless-task-queue = "обработка документов (Paperless)";
      paperless-web = "документы (Paperless)";
      phpfpm-firefly-iii = "финансы (Firefly)";
      podman-homemusic-hub = "HomeMusic";
      podman-youtube-pot = "доступ к YouTube для загрузок";
      postgresql = "база данных PostgreSQL";
      qbittorrent = "загрузка торрентов (qBittorrent)";
      redis-immich = "кэш Immich";
      redis-paperless = "кэш Paperless";
      restic-backups-files = "бэкап файлов";
      restic-backups-local = "локальный бэкап";
      restic-backups-offsite = "бэкап во внешнее хранилище";
      restic-backups-photos = "бэкап фото";
      restore-test = "пробное восстановление из бэкапа";
      scrutiny = "здоровье дисков (Scrutiny)";
      scrutiny-collector = "опрос здоровья дисков";
      smartd = "слежение за дисками (smartd)";
      sshd = "вход по SSH";
      statusbot-check = "утренняя проверка homelab";
      syncthing = "синхронизация файлов (Syncthing)";
      syncthing-init = "настройка Syncthing";
      tailscaled = "Tailscale";
      torrserver = "просмотр торрентов (TorrServer)";
      vaultwarden = "пароли (Vaultwarden)";
      webdav = "файлы по WebDAV";
    };

    systemd.services."notify-telegram@" = {
      description = "Tell Telegram that %i failed";
      # Ordered after the network and the early boot, but it must not pull them in. Starting a unit also starts what its
      # dependencies want and is not running: with the default Requires=sysinit.target a failed early-boot unit would be
      # started again by its own handler, fail again, and the boot would never finish (seen in the VM test).
      after = ["sysinit.target" "basic.target" "network-online.target"];
      before = ["shutdown.target"];
      conflicts = ["shutdown.target"];
      unitConfig = {
        DefaultDependencies = false;
        # A unit in a restart loop starts this many times a minute; the stamp below is the limit, not systemd's.
        StartLimitIntervalSec = 0;
      };
      path = [pkgs.curl pkgs.util-linux];
      scriptArgs = "%i";
      environment.TELEGRAM_API_BASE = cfg.apiBase;
      # One message per unit per hour. The stamp is written only after a message went out, by either way; `statusbot check`
      # reads it too. Some callers pass the unit with its suffix (%n), so it is cut off.
      script = ''
        unit=''${1%.service}
        stamp=$RUNTIME_DIRECTORY/$unit
        exec 9>"$RUNTIME_DIRECTORY/.lock-$unit"
        flock 9
        if [ -e "$stamp" ]; then
          age=$(($(date +%s) - $(stat -c %Y -- "$stamp")))
          # a stamp from the future (the clock was set back) counts as old
          if [ $age -ge 0 ] && [ $age -lt 3600 ]; then
            echo "$unit: already told within the hour"
            exit 0
          fi
        fi
        name_of() {
          case $1 in
            ${lib.concatStringsSep "\n            " (lib.mapAttrsToList (u: n: "${lib.escapeShellArg u}) echo ${lib.escapeShellArg n} ;;") cfg.names)}
          esac
        }
        # The same order as unitName in statusbot/report.go.
        name=$(name_of "$unit")
        if [ -z "$name" ] && [ "$unit" != "''${unit%%@*}" ]; then name=$(name_of "''${unit%%@*}@"); fi
        if [ -z "$name" ]; then name=$(systemctl show -P Description -- "$unit.service" || true); fi
        case $name in "" | "$unit.service") name=$unit ;; esac

        # Set by systemd when one unit triggered this; empty for a start by hand.
        case ''${MONITOR_SERVICE_RESULT:-} in
          exit-code) why="завершение с ошибкой, код ''${MONITOR_EXIT_STATUS:-?}" ;;
          signal | core-dump) why="процесс убит, сигнал ''${MONITOR_EXIT_STATUS:-?}" ;;
          timeout) why="слишком долго, остановка по времени" ;;
          oom-kill) why="не хватило памяти" ;;
          start-limit-hit) why="не запускается, слишком много попыток" ;;
          success) why="сбой при запуске или остановке" ;; # e.g. a failed dependency
          "") why="причина неизвестна" ;;
          *) why=$MONITOR_SERVICE_RESULT ;;
        esac
        if ! ${lib.getExe statusbot} send --level crit --what "$name" --where "homelab — $why" \
          --next "перешли это агенту (\`$unit\`)"; then
          # The fallback shares nothing with statusbot but the token, which stays out of argv, and the quiet night (send.go).
          hour=$(date +%-H) silent=false
          if [ "$hour" -ge 23 ] || [ "$hour" -lt 9 ]; then silent=true; fi
          printf 'url = "%s/bot%s/sendMessage"\n' "$TELEGRAM_API_BASE" "$TELEGRAM_TOKEN" |
            curl -sf --max-time 20 --retry 3 -o /dev/null -K - \
              --data-urlencode "chat_id=$TELEGRAM_CHAT_ID" \
              -d "disable_notification=$silent" \
              --data-urlencode "text=🔴 Сбой · $name"$'\n'"▸ homelab — $why"$'\n'"Дальше: перешли это агенту ($unit)"
        fi
        touch -- "$stamp"
      '';
      serviceConfig = {
        Type = "oneshot";
        EnvironmentFile = config.age.secrets.telegram.path;
        RuntimeDirectory = "notify-telegram";
        RuntimeDirectoryPreserve = true;
        TimeoutStartSec = "5min";
      };
    };

    # A host cannot report its own death, but its next boot can: a clean stop ends the previous journal with journald's own last
    # line, a power cut or a hang does not. Told once per boot, by Telegram, with the time it was away.
    systemd.services.no-clean-shutdown = {
      description = "Tell once per boot that the previous run ended without a shutdown";
      wantedBy = ["multi-user.target"];
      after = ["systemd-journal-flush.service"];
      restartIfChanged = false;
      environment.TELEGRAM_API_BASE = cfg.apiBase;
      # Not ordered after the network: after a power cut the router may come back later than this host, so it retries by itself.
      script = ''
        read -r up _ </proc/uptime
        up=''${up%.*}
        [ "$up" -lt 1800 ] || exit 0 # started by a switch, not by a boot
        last=$(journalctl -b -1 -n 1 -o cat --no-pager 2>/dev/null) || exit 0 # no earlier boot in the journal
        case $last in "" | "Journal stopped") exit 0 ;; esac
        gone=$(journalctl -b -1 -n 1 -o short-unix --no-pager | cut -d. -f1)
        back=$(($(date +%s) - up))
        echo "the previous run ended without a shutdown"
        for _ in $(seq 40); do
          ${lib.getExe statusbot} send --level warn --what "homelab выключился без завершения работы" \
            --where "homelab — пропал $(date -d "@$gone" '+%d.%m %H:%M'), включился $(date -d "@$back" '+%d.%m %H:%M'), это $(((back - gone) / 60)) мин" \
            --next "проверь, был ли дома свет" && exit 0
          sleep 30
        done
        exit 1
      '';
      serviceConfig = {
        Type = "exec"; # the boot does not wait for it
        RemainAfterExit = true; # a switch does not start it again
        EnvironmentFile = config.age.secrets.telegram.path;
      };
    };

    # After the backup window (offsite starts at 04:30).
    systemd.services.statusbot-check = {
      description = "Tell Telegram about new homelab problems and their recovery";
      startAt = "06:30";
      wants = ["network-online.target"];
      after = ["network-online.target" "gatus.service" "scrutiny.service"];
      path = [pkgs.restic pkgs.openssh config.systemd.package];
      environment = {
        RESTIC_CACHE_DIR = "/var/cache/statusbot";
        TELEGRAM_API_BASE = cfg.apiBase;
      };
      serviceConfig = {
        Type = "oneshot";
        ExecStart = "${lib.getExe statusbot} check /etc/statusbot.json";
        EnvironmentFile = config.age.secrets.telegram.path;
        CacheDirectory = "statusbot";
        StateDirectory = "statusbot-check";
        StateDirectoryMode = "0700";
        TimeoutStartSec = "20min";
      };
    };
    systemd.timers.statusbot-check.timerConfig.Persistent = true;

    # The body comes from gatus-alert.nix. Gatus fills the placeholders with plain text replacement,
    # [ALERT_TRIGGERED_OR_RESOLVED] last, so its value can carry the JSON that differs between the two cases: a failure
    # makes a sound, a recovery does not. Only strings from this repo go in; never [RESULT_ERRORS] or [RESULT_CONDITIONS],
    # which may break the JSON.
    services.gatus.settings.alerting.custom = {
      url = "${cfg.apiBase}/bot\${TELEGRAM_TOKEN}/sendMessage";
      method = "POST";
      headers.Content-Type = "application/json";
      placeholders.ALERT_TRIGGERED_OR_RESOLVED = {
        TRIGGERED = ''false,"text":"🔴 Сбой · не отвечает '';
        RESOLVED = ''true,"text":"✅ Снова в порядке · '';
      };
      default-alert = {
        failure-threshold = 3;
        success-threshold = 2;
        send-on-resolved = true;
      };
    };
    # When a send fails, the custom provider logs the request URL with the token in it (the stock telegram provider hides it).
    systemd.services.gatus.serviceConfig.LogFilterPatterns = "~/bot[0-9]+:";
    assertions = [
      {
        assertion = lib.all (e: lib.all (a: a.type == "custom" && a ? provider-override.body) (e.alerts or [])) (config.services.gatus.settings.endpoints or []);
        message = "telegram-notify.nix: every Gatus alert must come from gatus-alert.nix (type custom, with its own body).";
      }
    ];
  };
}
