# Life tracking (dispatcher docs/life-tracking-spec.md, ticket 08): the openGym server on homelab and the dispatcher
# gateway's openGym link. Plan: ~/.agents/handoffs/life-tracking-research/rollout-08.md.
#
# `stage` is the one switch; raise it one step per deploy, never skip:
#   1  openGym up at https://gym.<domain>: LAN and the `home` tunnel only (the WAN forwards only 8443 and Pumpkin;
#      Caddy also refuses non-private peers), password login for the one-time phone pairing, webhooks to loopback
#      only. Sign-up is still open so the owner can make the first (only) profile.
#   2  invite-only from now on, and the two agenix secrets the owner made after stage 1 (the openGym webhook's signing
#      secret, a read token) are decrypted to /run/agenix. Gate before 3: `test -s` on both files on homelab.
#   3  the gateway's life tracking with the openGym link, and the Gatus check of /healthz/opengym. Needs the
#      dispatcher input at a revision with `services.dispatcher-gateway.life` (after the umbrella's dispatcher merge
#      and input bump) and `programmeStart` set to a Monday.
# Going back one stage is the same edit in reverse plus a deploy; openGym's data stays in /var/lib/opengym either way.
{
  config,
  lib,
  inputs,
  ...
}: let
  stage = 1;

  domain = "rakhmatullin.dev"; # as in configuration.nix
  host = "gym.${domain}";
  # 3000 is AdGuard's; the API listens on every address, so the unit below only lets loopback in or out.
  apiPort = 3040;
  api = "http://127.0.0.1:${toString apiPort}";

  # Stage 3. The first day of programme week 1 (YYYY-MM-DD), a Monday: programme weeks run Monday to Sunday.
  programmeStart = null;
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
      ];

      services.opengym = {
        enable = true;
        inherit apiPort;
        rpId = host;
        origin = "https://${host}";
        inviteOnly = stage >= 2;
        allowGuest = false;
        environment = {
          # Name and password sign-in in the laptop browser, for the one-time "Pair the mobile app" code.
          PASSWORD_LOGIN = "1";
          # Signed webhooks; plain http only to a home-network address or one listed below: the gateway's bot
          # listener at http://127.0.0.1:37743/hooks/opengym (`localhost` by name is always refused).
          INTEGRATIONS = "webhook";
          INTEGRATIONS_ALLOW_LAN = "1";
          ALLOWED_PRIVATE_IPS = "127.0.0.1";
          # Only Caddy reaches the API (below), and Caddy sets the forwarding headers itself: the sign-in throttle
          # sees the phone's or laptop's address instead of 127.0.0.1.
          TRUST_PROXY = "1";
        };
      };

      # Loopback only, both ways: Caddy, Gatus and the gateway come in; the webhook goes out to the gateway. Nothing
      # from the LAN reaches the port directly (eno1 is a trusted firewall interface) and nothing leaves the host.
      systemd.services.opengym-api.serviceConfig = {
        IPAddressDeny = "any";
        IPAddressAllow = "localhost";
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
            handle /api/* {
              reverse_proxy 127.0.0.1:${toString apiPort}
            }
            handle {
              root * ${config.services.opengym.web.root}
              try_files {path} /index.html
              file_server
            }
          }
        '';
      };

      # The health route writes and removes a probe file under the data directory, so it fails when the disk does.
      services.gatus.settings.endpoints = [
        {
          name = "opengym";
          url = "${api}/api/health";
          interval = "1m";
          conditions = ["[STATUS] == 200"];
          alerts = [{type = "telegram";}];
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
          alerts = [
            {
              type = "telegram";
              description = "the openGym link of life tracking is broken: workouts and weigh-ins do not reach the gateway";
            }
          ];
        }
      ];
    })
  ];
}
