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
      description = "Short name of a service (without `.service`; `x@` for every instance of x) for the owner's messages. Without one the systemd description is used.";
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

    # Read as «Failure · <name>» and «Back to normal · <name>», so a noun. Units of nixos-private are named there.
    services.telegram-notify.names = {
      "acme-order-renew-rakhmatullin.dev" = "site certificate renewal";
      "acme-rakhmatullin.dev" = "site certificate";
      adguardhome = "AdGuard, home DNS";
      backup-vaultwarden = "password backup (Vaultwarden)";
      beszel-agent = "server load collector (Beszel)";
      beszel-hub = "load charts (Beszel)";
      btrbk-local = "local disk snapshots";
      caddy = "entry to all homelab sites (Caddy)";
      "container@pumpkin" = "Minecraft server";
      firefly-iii-cron = "Firefly daily job";
      firefly-iii-setup = "Firefly setup";
      flaresolverr = "site protection bypass for torrent search";
      forgejo = "Forgejo, home git";
      forgejo-dump = "Forgejo backup";
      gatus = "site checks (Gatus)";
      harmonia = "nix build cache";
      homemusic-build = "HomeMusic build";
      homepage-dashboard = "home page";
      immich-machine-learning = "photo recognition (Immich)";
      immich-public-proxy = "public photo links";
      immich-server = "photos (Immich)";
      influxdb2 = "disk health database (InfluxDB)";
      jackett = "torrent search (Jackett)";
      jackett-indexers = "torrent search setup (Jackett)";
      jellyfin = "movies (Jellyfin)";
      karakeep-browser = "bookmark browser (Karakeep)";
      karakeep-web = "bookmarks (Karakeep)";
      karakeep-workers = "bookmark processing (Karakeep)";
      meilisearch = "bookmark search (Meilisearch)";
      navidrome = "music (Navidrome)";
      nftables = "firewall";
      nh-clean = "old nix build cleanup";
      nix-gc = "nix store cleanup";
      nix-optimise = "nix store optimisation";
      no-clean-shutdown = "check of the last shutdown";
      opencloud = "file cloud (OpenCloud)";
      paperless-consumer = "document intake (Paperless)";
      paperless-exporter = "document export (Paperless)";
      paperless-scheduler = "Paperless scheduler";
      paperless-task-queue = "document processing (Paperless)";
      paperless-web = "documents (Paperless)";
      phpfpm-firefly-iii = "finances (Firefly)";
      podman-homemusic-hub = "HomeMusic";
      podman-youtube-pot = "YouTube access for downloads";
      postgresql = "PostgreSQL database";
      qbittorrent = "torrent downloads (qBittorrent)";
      redis-immich = "Immich cache";
      redis-paperless = "Paperless cache";
      restic-backups-files = "file backup";
      restic-backups-local = "local backup";
      restic-backups-offsite = "offsite backup";
      restic-backups-photos = "photo backup";
      restore-test = "trial restore from backup";
      scrutiny = "disk health (Scrutiny)";
      scrutiny-collector = "disk health poll";
      smartd = "disk monitoring (smartd)";
      sshd = "SSH login";
      statusbot-check = "homelab morning check";
      syncthing = "file sync (Syncthing)";
      syncthing-init = "Syncthing setup";
      tailscaled = "Tailscale";
      torrserver = "torrent streaming (TorrServer)";
      vaultwarden = "passwords (Vaultwarden)";
      webdav = "files over WebDAV";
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
          exit-code) why="exited with an error, code ''${MONITOR_EXIT_STATUS:-?}" ;;
          signal | core-dump) why="process killed, signal ''${MONITOR_EXIT_STATUS:-?}" ;;
          timeout) why="took too long, stopped by the timeout" ;;
          oom-kill) why="out of memory" ;;
          start-limit-hit) why="does not start, too many attempts" ;;
          success) why="failed while starting or stopping" ;; # e.g. a failed dependency
          "") why="reason unknown" ;;
          *) why=$MONITOR_SERVICE_RESULT ;;
        esac
        if ! ${lib.getExe statusbot} send --level crit --what "$name" --where "homelab — $why" \
          --next "forward this to an agent (\`$unit\`)"; then
          # The fallback shares nothing with statusbot but the token, which stays out of argv, and the quiet night (send.go).
          hour=$(date +%-H) silent=false
          if [ "$hour" -ge 23 ] || [ "$hour" -lt 9 ]; then silent=true; fi
          printf 'url = "%s/bot%s/sendMessage"\n' "$TELEGRAM_API_BASE" "$TELEGRAM_TOKEN" |
            curl -sf --max-time 20 --retry 3 -o /dev/null -K - \
              --data-urlencode "chat_id=$TELEGRAM_CHAT_ID" \
              -d "disable_notification=$silent" \
              --data-urlencode "text=🔴 Failure · $name"$'\n'"▸ homelab — $why"$'\n'"Next: forward this to an agent ($unit)"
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
          ${lib.getExe statusbot} send --level warn --what "homelab went off without a shutdown" \
            --where "homelab — gone since $(date -d "@$gone" '+%d.%m %H:%M'), back at $(date -d "@$back" '+%d.%m %H:%M'), down for $(((back - gone) / 60)) min" \
            --next "check whether the power was out at home" && exit 0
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
        TRIGGERED = ''false,"text":"🔴 Failure · no answer from '';
        RESOLVED = ''true,"text":"✅ Back to normal · '';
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
