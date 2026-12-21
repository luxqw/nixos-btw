# Life tracking (dispatcher docs/life-tracking-spec.md, ticket 10): the openNutrition server on homelab, LAN and the
# `home` tunnel only. Research: ~/.agents/handoffs/life-tracking-research/R8-opennutrition-selfhost.md.
#
# `stage` is the rollout switch, as in opengym.nix; 2 includes 1:
#   1  openNutrition up at https://nutrition.<domain> on homelab's PostgreSQL (socket, peer auth, no password), the
#      nightly dump, Gatus and the egress rule.
#   2  the gateway reads the diary (dispatcher ticket 11): the read token the owner made in the app during stage 1 is
#      decrypted to /run/agenix, the gateway gets it and `settings.life.opennutrition`, and Gatus checks
#      /healthz/opennutrition. Needs signupOpen = false, secrets/homelab/dispatcher-opennutrition-token.age committed,
#      the dispatcher input at a revision with `services.dispatcher-gateway.life.opennutrition`, and life tracking on
#      (opengym.nix stage 3).
# Going back is 2 -> 1 plus a deploy; the diary stays in PostgreSQL either way.
#
# `signupOpen` is separate from the stages: true only until the owner's account exists (the first deploy), then false
# and never true again. The first account on an empty server becomes the admin even with REGISTRATION_OPEN=false, so
# while true Caddy asks for the lux password (caddy-auth, as on the other guarded sites) on the sign-up routes. Once
# the account exists, sign-up is invite-only inside the app and the guard goes.
#
# Upgrades: the app migrates the database forward on its first database use and has no down migrations, so a NixOS
# rollback after a version bump meets the newer schema. Dump before every bump:
# `systemctl start postgresqlBackup-opennutrition`.
#
# One-offs, as the service user (peer auth): `sudo -u opennutrition opennutrition-seed` loads upstream's generic foods
# (363 USDA Foundation foods, 14 supplement labels; no network, safe to repeat); `sudo -u opennutrition
# opennutrition-invite "<note>"` makes an invite code.
{
  config,
  lib,
  pkgs,
  ...
}: let
  stage = 2;
  signupOpen = false;

  # The openGym origin is the one other site the app talks to (INTEGRATION_ORIGINS), and the domain comes from it.
  gymOrigin = config.services.opengym.origin;
  domain = lib.removePrefix "https://gym." gymOrigin;
  host = "nutrition.${domain}";
  # 3000 is AdGuard's; 3010-3040 are ipp, karakeep, anix and openGym.
  port = 3050;
  gatusAlert = import ./gatus-alert.nix {inherit lib;};
  api = "http://127.0.0.1:${toString port}";
  user = "opennutrition";
  stateDir = "/var/lib/opennutrition";
  # services.postgresqlBackup writes <db>.sql.zstd here; /var/lib is in both restic sets, /var/lib/postgresql is not
  # in the offsite one.
  dumpDir = "/var/lib/backups/postgresql";

  package = pkgs.callPackage ./opennutrition-package.nix {};

  environment = {
    NODE_ENV = "production";
    NEXT_TELEMETRY_DISABLED = "1";
    HOSTNAME = "127.0.0.1";
    PORT = toString port;
    # postgres.js: no host in the URL, so PGHOST; a host with a slash is the socket directory. The user is the OS user.
    DATABASE_URL = "postgres:///${user}";
    PGHOST = "/run/postgresql";
    AUTO_MIGRATE = "true";
    APP_URL = "https://${host}";
    # Caddy sets X-Forwarded-For and the vhost strips CF-Connecting-IP and X-Real-IP, which the app would believe first.
    TRUST_PROXY = "true";
    LOGIN_REQUIRED = "true";
    REGISTRATION_OPEN = "false";
    OPENGYM_URL = gymOrigin;
    INTEGRATION_ORIGINS = gymOrigin;
    # Barcode lookups. The project's own address, never a person's.
    OFF_ENABLED = "true";
    OFF_USER_AGENT = "openNutrition/${package.version} (self-hosted; https://github.com/DuarteSantos8/openNutrition)";
    DSLD_ENABLED = "false";
    USDA_ENABLED = "false";
    AI_PROVIDER = "none";
    UPLOAD_DIR = "${stateDir}/uploads";
  };

  # The seed and invite commands with the service's environment; run them as the service user.
  tool = name:
    pkgs.writeShellScriptBin "opennutrition-${name}" ''
      ${lib.concatStrings (lib.mapAttrsToList (k: v: "export ${k}=${lib.escapeShellArg v}\n") environment)}
      exec ${package}/bin/opennutrition-${name} "$@"
    '';

  # The app believes CF-Connecting-IP first, then X-Forwarded-For, then X-Real-IP (src/server/http.ts clientIp).
  # Caddy replaces a client's X-Forwarded-For itself but would pass the other two through.
  proxyApp = extra: ''
    reverse_proxy ${api} {
      header_up -CF-Connecting-IP
      header_up -X-Real-IP
      ${extra}
    }
  '';
in
  lib.mkMerge [
    {
      assertions = [
        {
          assertion = builtins.elem stage [1 2];
          message = "hosts/homelab/opennutrition.nix: stage must be 1 or 2.";
        }
        {
          assertion = stage == 1 || !signupOpen;
          message = "hosts/homelab/opennutrition.nix: set signupOpen = false before stage 2.";
        }
        {
          assertion = lib.hasPrefix "https://gym." gymOrigin && config.security.acme.certs ? ${domain};
          message = "hosts/homelab/opennutrition.nix: the domain comes from openGym's origin (https://gym.<domain>) and needs the *.<domain> certificate.";
        }
      ];

      users.users.${user} = {
        isSystemUser = true;
        group = user;
        home = stateDir;
      };
      users.groups.${user} = {};

      # The database and its owner role of the same name: peer auth over the socket, no password.
      services.postgresql = {
        # Immich enables it too; stated here so this service does not depend on that.
        enable = true;
        ensureDatabases = [user];
        ensureUsers = [
          {
            name = user;
            ensureDBOwnership = true;
          }
        ];
      };

      environment.systemPackages = [(tool "seed") (tool "invite")];

      systemd.services.opennutrition = {
        description = "openNutrition food diary";
        wantedBy = ["multi-user.target"];
        # postgresql.target includes postgresql-setup, which creates the role and the database. No app without the egress
        # rule below.
        requires = ["postgresql.target" "nftables.service"];
        after = ["network-online.target" "postgresql.target" "nftables.service"];
        wants = ["network-online.target"];
        inherit environment;
        serviceConfig = {
          ExecStart = lib.getExe package;
          User = user;
          Group = user;
          StateDirectory = "opennutrition";
          StateDirectoryMode = "0750";
          Restart = "on-failure";
          RestartSec = 5;
          NoNewPrivileges = true;
          ProtectSystem = "strict";
          ProtectHome = true;
          PrivateTmp = true;
          PrivateDevices = true;
          ProtectKernelTunables = true;
          ProtectKernelModules = true;
          ProtectKernelLogs = true;
          ProtectControlGroups = true;
          ProtectClock = true;
          ProtectHostname = true;
          ProtectProc = "invisible";
          ProcSubset = "pid";
          CapabilityBoundingSet = "";
          RestrictAddressFamilies = ["AF_INET" "AF_INET6" "AF_UNIX"];
          RestrictNamespaces = true;
          RestrictRealtime = true;
          RestrictSUIDSGID = true;
          LockPersonality = true;
          SystemCallArchitectures = "native";
          # MemoryDenyWriteExecute stays off: V8's JIT needs it.
          UMask = "0027";
        };
      };

      # The server fetches URLs that a signed-in user or the admin types (openGym link probes, an Ollama address), and
      # several services on this host take requests without a login. So its user may open TCP to public addresses only
      # (Open Food Facts) over IPv4, plus DNS; every new IPv6 TCP connection is refused, since a global v6 address of this
      # host or of a LAN device is not a private range (Node falls back to IPv4 on the reset); Postgres is the Unix socket. The match is on the opening SYN, so answers on incoming
      # connections (Caddy, Gatus) pass. Consequence: the app's own "body weight from openGym" link cannot reach openGym;
      # the gateway reads openGym directly. `meta skuid` needs the user when the ruleset loads; the build-time check has
      # no such user and checks against root instead (as in opengym.nix).
      networking.nftables.preCheckRuleset = ''
        sed -i 's/meta skuid "${user}"/meta skuid "root"/g' ruleset.conf
      '';
      networking.nftables.tables.opennutrition-egress = {
        family = "inet";
        content = ''
          chain output {
            type filter hook output priority filter; policy accept;
            meta skuid "${user}" tcp dport 53 accept
            meta skuid "${user}" tcp flags & (fin | syn | rst | ack) == syn ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16 } counter reject with tcp reset
            meta skuid "${user}" tcp flags & (fin | syn | rst | ack) == syn meta nfproto ipv6 counter reject with tcp reset
          }
        '';
      };

      # A peer outside the private ranges (10/8 covers the `home` tunnel) is dropped even if a port forward ever reaches
      # 443. `route` keeps the written order: Caddy would otherwise sort `abort` after the `handle` blocks.
      services.caddy.virtualHosts.${host} = {
        useACMEHost = domain;
        extraConfig = ''
          @outside not remote_ip private_ranges
          encode zstd gzip
          route {
            abort @outside
            ${lib.optionalString signupOpen ''
            @signup path /api/v1/auth/register /api/v1/auth/passkey/register /api/v1/auth/passkey/register/*
            handle @signup {
              basic_auth {
                lux {$ADMIN_HASH}
              }
              ${proxyApp "header_up -Authorization"}
            }
          ''}
            handle {
              ${proxyApp ""}
            }
          }
        '';
      };

      # The health route runs `select 1`, so it fails when the database does. The second check goes the way the phone
      # does (name, certificate, Caddy); the body tells the app's answer from anything else.
      services.gatus.settings.endpoints = [
        {
          name = "opennutrition";
          url = "${api}/api/v1/health";
          interval = "1m";
          conditions = ["[STATUS] == 200"];
          alerts = gatusAlert {
            where = "homelab, сервер openNutrition";
            next = "systemctl status opennutrition";
          };
        }
        {
          name = "opennutrition-web";
          url = "https://${host}/api/v1/health";
          interval = "1m";
          conditions = ["[STATUS] == 200" "[BODY].ok == true"];
          alerts = gatusAlert {
            where = "https://${host}, путь телефона: DNS, сертификат, Caddy";
            next = "systemctl status caddy opennutrition";
          };
        }
      ];

      # Backup: homelab's offsite restic leaves /var/lib/postgresql out, so a consistent nightly dump goes to a path both
      # restic sets carry (local 03:00, offsite 04:30). The module creates the directory (tmpfiles, owner postgres). The
      # uploads under /var/lib/opennutrition are in both sets already. The dump has no CREATE DATABASE (pgdumpOptions
      # ""), so it restores into any empty database: `sudo -u postgres createdb -O opennutrition <name>`, then
      # `zstd -dc <dump> | sudo -u postgres psql -v ON_ERROR_STOP=1 -d <name>`; to put it live, stop the app and swap names.
      services.postgresqlBackup = {
        enable = true;
        databases = [user];
        location = dumpDir;
        startAt = "*-*-* 02:30:00";
        compression = "zstd";
        pgdumpOptions = "";
      };
      # A night missed while the host was down runs at the next boot.
      systemd.timers."postgresqlBackup-${user}".timerConfig.Persistent = true;
    }

    (lib.mkIf (stage >= 2) {
      age.secrets.dispatcher-opennutrition-token.file = ../../secrets/homelab/dispatcher-opennutrition-token.age;
    })

    # optionalAttrs, not mkIf: before the dispatcher input bump the gateway module has no `life.opennutrition` option.
    (lib.optionalAttrs (stage >= 2) {
      assertions = [
        {
          assertion = lib.attrByPath ["life" "enabled"] false config.services.dispatcher-gateway.settings;
          message = "hosts/homelab/opennutrition.nix: stage 2 needs the gateway's life tracking on (opengym.nix stage 3).";
        }
      ];

      # The gateway reads /api/v1/integration/summary on loopback, past Caddy, with a summary:read token.
      services.dispatcher-gateway.life.opennutrition.tokenFile = config.age.secrets.dispatcher-opennutrition-token.path;
      services.dispatcher-gateway.settings.life.opennutrition.url = api;

      # 503 while the gateway's last read failed (token refused, server down); 200 before the first read.
      services.gatus.settings.endpoints = [
        {
          name = "dispatcher-opennutrition";
          url = "http://127.0.0.1:${toString config.services.dispatcher-gateway.approval.botPort}/healthz/opennutrition";
          interval = "1m";
          conditions = ["[STATUS] == 200"];
          alerts = gatusAlert {
            where = "связь шлюза dispatcher с openNutrition";
            next = "journalctl -u dispatcher-gateway -n 50";
          };
        }
      ];
    })
  ]
