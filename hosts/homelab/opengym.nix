# Life tracking (dispatcher docs/life-tracking-spec.md, ticket 08): the openGym server on homelab and the dispatcher
# gateway's openGym link. Plan: ~/.agents/handoffs/life-tracking-research/rollout-08.md.
#
# `stage` is the rollout switch; each stage includes the ones below it. The plan goes from 1 straight to 3 in one
# deploy (the secrets and the gateway link together); 2 on its own is a fallback, not a required step:
#   1  openGym up at https://gym.<domain>: LAN and the `home` tunnel only (the WAN forwards only 8443 and Pumpkin;
#      Caddy also refuses non-private peers), password login for the one-time phone pairing, webhooks to the
#      gateway's hook only.
#   2  the two agenix secrets the owner made during stage 1 (the openGym webhook's signing secret, a read token) are
#      decrypted to /run/agenix. Needs both .age files committed under secrets/homelab/.
#   3  the gateway's life tracking with the openGym link, and the Gatus check of /healthz/opengym. Needs what 2 needs,
#      the dispatcher input at a revision with `services.dispatcher-gateway.life`, and `programmeStart` set to a Monday.
# Going back is the same edit in reverse (3 -> 1, or 3 -> 2 to keep only the secrets) plus a deploy; openGym's data
# stays in /var/lib/opengym either way.
#
# `signupOpen` is separate from the stages: true only until the owner's profile exists (the first stage 1 deploy), then
# false and never true again. While true, Caddy asks for the lux password (caddy-auth, as on the other guarded sites)
# on the sign-up routes. With sign-up closed and no profile, nobody could make the first invite code (openGym
# docs/SELF_HOSTING.md), so it cannot start closed.
{
  config,
  lib,
  pkgs,
  inputs,
  ...
}: let
  stage = 3;
  signupOpen = false;

  domain = "rakhmatullin.dev"; # as in configuration.nix
  host = "gym.${domain}";
  # 3000 is AdGuard's; the API listens on every address, so the unit below only lets loopback in or out.
  apiPort = 3040;
  gatusAlert = import ./gatus-alert.nix {inherit lib;};
  api = "http://127.0.0.1:${toString apiPort}";
  # The only place openGym may connect to: a loopback Caddy site that passes /hooks/opengym on to the gateway.
  hookPort = 37750;
  # The local socket of openGym's own recovery command; its default is under the unit's private /tmp.
  adminSocketDir = "/run/opengym";
  apiPackage = config.services.opengym.package.opengym-api;

  # Upstream contrib/nix/api.nix (v1.4.6) installs only node_modules, coach and the top-level *.js, but server.js and
  # permissions.js import ./integrations, ./library, ./oidc, ./trainers and ./sources: the unit dies with
  # ERR_MODULE_NOT_FOUND. Ship the same directories as upstream's api/Dockerfile. Drop this once a release fixes api.nix.
  upstreamPkgs = inputs.opengym.packages.${pkgs.stdenv.hostPlatform.system};
  opengymPkgs =
    upstreamPkgs
    // {
      opengym-api = upstreamPkgs.opengym-api.overrideAttrs (old: {
        postInstall =
          (old.postInstall or "")
          + ''
            cp -r library oidc integrations trainers sources $out/lib/opengym-api/
          '';
      });
    };

  # openGym's sign-in throttle believes CF-Connecting-IP first, then X-Forwarded-For, then X-Real-IP (api/server.js
  # limitAddress). Caddy replaces a client's X-Forwarded-For itself but would pass the other two through.
  proxyApi = extra: ''
    reverse_proxy 127.0.0.1:${toString apiPort} {
      header_up -CF-Connecting-IP
      header_up -X-Real-IP
      ${extra}
    }
  '';

  # Stage 3. The first day of programme week 1 (YYYY-MM-DD), a Monday: programme weeks run Monday to Sunday.
  programmeStart = "2026-12-07";
  # Stage 3. Routine names exactly as in the imported plan (a new import changes every routine id, not the names).
  strengthRoutines = ["Верх A" "Низ A" "Верх B" "Низ B"];
  shortRoutines = ["Шея и осанка 1" "Шея и осанка 2" "Шея и осанка 3"];

  secret = name: {file = ../../secrets/homelab + "/${name}.age";};

  # Day of the week of a YYYY-MM-DD date, 0 = Sunday .. 6 = Saturday (Sakamoto's method).
  weekday = date: let
    p = map lib.toIntBase10 (lib.splitString "-" date);
    m = builtins.elemAt p 1;
    d = builtins.elemAt p 2;
    y =
      builtins.elemAt p 0
      - (
        if m < 3
        then 1
        else 0
      );
    t = builtins.elemAt [0 3 2 5 0 3 5 1 4 6 2 4] (m - 1);
    s = y + y / 4 - y / 100 + y / 400 + t + d;
  in
    s - 7 * (s / 7);
in {
  imports = [inputs.opengym.nixosModules.opengym];

  config = lib.mkMerge [
    {
      assertions = [
        {
          assertion = builtins.elem stage [1 2 3];
          message = "hosts/homelab/opengym.nix: stage must be 1, 2 or 3.";
        }
        {
          assertion = stage == 1 || !signupOpen;
          message = "hosts/homelab/opengym.nix: set signupOpen = false before stage 2.";
        }
      ];

      services.opengym = {
        enable = true;
        package = opengymPkgs;
        inherit apiPort;
        rpId = host;
        origin = "https://${host}";
        inviteOnly = !signupOpen;
        allowGuest = false;
        environment = {
          # Name and password sign-in in the laptop browser, for the one-time "Pair the mobile app" code.
          PASSWORD_LOGIN = "1";
          # Signed webhooks; plain http only to a home-network address or one listed below. The webhook URL is
          # http://127.0.0.1:37750/hooks/opengym (`localhost` by name is always refused). openGym lets a profile name
          # any port and path there; the firewall rule below is what holds it to that one.
          INTEGRATIONS = "webhook";
          INTEGRATIONS_ALLOW_LAN = "1";
          ALLOWED_PRIVATE_IPS = "127.0.0.1";
          # The sign-in throttle counts the phone's or laptop's address (Caddy's X-Forwarded-For) instead of
          # 127.0.0.1. Only Caddy and this host's own processes reach the API.
          TRUST_PROXY = "1";
          ADMIN_SOCKET_DIR = adminSocketDir;
        };
      };

      # A recovery code for a locked-out profile: `sudo -u opengym opengym-recover "<profile name>"`.
      environment.systemPackages = [
        (pkgs.writeShellScriptBin "opengym-recover" ''
          ADMIN_SOCKET_DIR=${adminSocketDir} exec ${lib.getExe apiPackage.nodejs} ${apiPackage}/lib/opengym-api/recover.js "$@"
        '')
      ];

      systemd.services.opengym-api = {
        # No API without the egress rule below.
        requires = ["nftables.service"];
        after = ["nftables.service"];
        # On top of the module's own hardening.
        serviceConfig = {
          # Loopback only, both ways: Caddy, Gatus and the gateway come in; the webhook goes out. Nothing from the LAN
          # reaches the port directly (eno1 is a trusted firewall interface) and nothing leaves the host.
          IPAddressDeny = "any";
          IPAddressAllow = "localhost";
          RuntimeDirectory = "opengym";
          RuntimeDirectoryMode = "0700";
          CapabilityBoundingSet = "";
          RestrictAddressFamilies = ["AF_INET" "AF_INET6" "AF_UNIX"];
          ProtectKernelLogs = true;
          ProtectClock = true;
          ProtectHostname = true;
          ProtectProc = "invisible";
          ProcSubset = "pid";
          RestrictRealtime = true;
          SystemCallArchitectures = "native";
          UMask = "0027";
        };
      };

      # openGym posts to whatever loopback URL a signed-in profile enters, and several services there take requests
      # without a login. So its user may open a TCP connection to the hook site and nowhere else. The match is on the
      # opening SYN only: answers on connections that came in (Caddy, Gatus, the gateway) pass.
      # `meta skuid` needs the user when the ruleset loads (the activation script creates it first); the build-time
      # ruleset check has no such user and checks against root instead.
      networking.nftables.preCheckRuleset = ''
        sed -i 's/meta skuid "${config.systemd.services.opengym-api.serviceConfig.User}"/meta skuid "root"/g' ruleset.conf
      '';
      networking.nftables.tables.opengym-egress = {
        family = "inet";
        content = ''
          chain output {
            type filter hook output priority filter; policy accept;
            meta skuid "${config.systemd.services.opengym-api.serviceConfig.User}" ip daddr 127.0.0.1 tcp dport ${toString hookPort} accept
            meta skuid "${config.systemd.services.opengym-api.serviceConfig.User}" tcp flags & (fin | syn | rst | ack) == syn counter reject with tcp reset
          }
        '';
      };

      # Same origin for the app and /api (passkeys and the pairing code need it). A peer outside the private ranges
      # (10/8 covers the `home` tunnel) is dropped even if a port forward ever reaches 443. `route` keeps the written
      # order: Caddy would otherwise sort `abort` after the `handle` blocks, which never fall through.
      services.caddy.virtualHosts.${host} = {
        useACMEHost = domain;
        extraConfig = ''
          @outside not remote_ip private_ranges
          encode zstd gzip
          route {
            abort @outside
            ${lib.optionalString signupOpen ''
            handle /api/register/* {
              basic_auth {
                lux {$ADMIN_HASH}
              }
              ${proxyApi "header_up -Authorization"}
            }
          ''}
            handle /api/* {
              ${proxyApi ""}
            }
            # As the module's own nginx site does: browsers keep the exercise media, other sites cannot embed them
            # (licensed for openGym only, NOTICE.md). A missing file is a 404, not the app's index page.
            handle /exercise-media/* {
              root * ${config.services.opengym.web.root}
              header Cross-Origin-Resource-Policy same-origin
              @present file
              header @present Cache-Control "public, max-age=2592000"
              file_server
            }
            handle {
              root * ${config.services.opengym.web.root}
              try_files {path} /index.html
              file_server
            }
          }
        '';
      };

      services.caddy.virtualHosts."http://127.0.0.1:${toString hookPort}".extraConfig = ''
        bind 127.0.0.1
        handle /hooks/opengym {
          reverse_proxy 127.0.0.1:${toString config.services.dispatcher-gateway.approval.botPort}
        }
        handle {
          respond 404
        }
      '';

      # The health route writes and removes a probe file under the data directory, so it fails when the disk does.
      # The second check goes the way the phone does: name, certificate, Caddy; the body tells the API's answer from
      # the app's index page.
      services.gatus.settings.endpoints = [
        {
          name = "opengym";
          url = "${api}/api/health";
          interval = "1m";
          conditions = ["[STATUS] == 200"];
          alerts = gatusAlert {
            where = "homelab, сервер openGym";
            next = "systemctl status opengym-api";
          };
        }
        {
          name = "opengym-web";
          url = "https://${host}/api/health";
          interval = "1m";
          conditions = ["[STATUS] == 200" "[BODY].ok == true"];
          alerts = gatusAlert {
            where = "https://${host}, путь телефона: DNS, сертификат, Caddy";
            next = "systemctl status caddy opengym-api";
          };
        }
      ];

      # Backup: /var/lib/opengym (db.json, state-<uid>.json, secret, integrations/) is under /var/lib, which
      # restic-backups-local (03:00) and restic-backups-offsite (04:30) already back up; nothing to add.
    }

    (lib.mkIf (stage >= 2) {
      age.secrets = {
        dispatcher-opengym-webhook = secret "dispatcher-opengym-webhook";
        dispatcher-opengym-token = secret "dispatcher-opengym-token";
      };
    })

    # optionalAttrs, not mkIf: before the dispatcher input bump the gateway module has no `life` option at all.
    (lib.optionalAttrs (stage >= 3) {
      assertions = [
        {
          assertion = programmeStart != null && builtins.match "[0-9]{4}-[0-9]{2}-[0-9]{2}" programmeStart != null && weekday programmeStart == 1;
          message = "hosts/homelab/opengym.nix: programmeStart must be a Monday as YYYY-MM-DD before stage 3.";
        }
      ];

      services.dispatcher-gateway.life.opengym = {
        webhookSecretFile = config.age.secrets.dispatcher-opengym-webhook.path;
        tokenFile = config.age.secrets.dispatcher-opengym-token.path;
      };
      services.dispatcher-gateway.settings.life = {
        enabled = true;
        programme_start = programmeStart;
        opengym = {
          url = api;
          strength_routines = strengthRoutines;
          short_routines = shortRoutines;
        };
      };

      # 503 while the link is broken: openGym unreadable, the webhook secret unreadable, or a plan routine in
      # neither list above. /status shows it through Gatus.
      services.gatus.settings.endpoints = [
        {
          name = "dispatcher-opengym";
          url = "http://127.0.0.1:${toString config.services.dispatcher-gateway.approval.botPort}/healthz/opengym";
          interval = "1m";
          conditions = ["[STATUS] == 200"];
          alerts = gatusAlert {
            where = "связь шлюза dispatcher с openGym";
            next = "journalctl -u dispatcher-gateway -n 50";
          };
        }
      ];
    })
  ];
}
