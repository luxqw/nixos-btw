# Forgejo (workflow-review 2026-12-17, plan v4 B3-1 / T3 P1.1): the private issue and PR store that T3 shows in its
# Issues and Pull requests tabs. Stock module, forgejo-lts, sqlite. HTTP on loopback only; Caddy publishes it as
# forgejo.rakhmatullin.dev on the LAN and the `home` WireGuard (default_bind in configuration.nix), never on the WAN.
# git over ssh goes through the system sshd as user `forgejo` (keys managed by Forgejo).
# Backup: one uncompressed tar dump at 02:30, overwritten daily (restic dedups it; `local` runs at 03:00, `offsite` at
# 04:30); restore-test (configuration.nix) restores it monthly from offsite and opens its database.
# Rollback: remove the import and redeploy; move /var/lib/forgejo to the removed-items folder.
{
  config,
  lib,
  ...
}: let
  domain = "rakhmatullin.dev";
  cfg = config.services.forgejo;
in {
  services.forgejo = {
    enable = true;
    database.type = "sqlite3";
    lfs.enable = false;
    settings = {
      server = {
        DOMAIN = "forgejo.${domain}";
        ROOT_URL = "https://forgejo.${domain}/";
        HTTP_ADDR = "127.0.0.1";
        HTTP_PORT = 3070;
        SSH_DOMAIN = "forgejo.${domain}";
        SSH_PORT = 22;
        START_SSH_SERVER = false;
      };
      service.DISABLE_REGISTRATION = true;
      repository = {
        FORCE_PRIVATE = true;
        DEFAULT_PRIVATE = "private";
        # A first `git push` to lux/<name> creates the repo, private like all others.
        ENABLE_PUSH_CREATE_USER = true;
      };
      session.COOKIE_SECURE = true;
      actions.ENABLED = false;
      # No outgoing mail is configured; nothing should try.
      mailer.ENABLED = false;
    };
    dump = {
      enable = true;
      type = "tar";
      file = "forgejo-dump";
      interval = "02:30";
    };
  };

  # T3 P1.2 without sudo: the admin user `lux` exists from the first start, with a random password that is never stored
  # or shown (a web login, if ever wanted: `forgejo admin user change-password`). The address is a placeholder (no
  # mailer). Idempotent: does nothing once lux exists.
  systemd.services.forgejo-admin-lux = {
    description = "Create the Forgejo admin user lux once";
    wantedBy = ["multi-user.target"];
    after = ["forgejo.service"];
    requires = ["forgejo.service"];
    path = [cfg.package];
    environment = {
      USER = cfg.user;
      HOME = cfg.stateDir;
      FORGEJO_WORK_DIR = cfg.stateDir;
      FORGEJO_CUSTOM = cfg.customDir;
    };
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
      User = cfg.user;
      Group = cfg.group;
      WorkingDirectory = cfg.stateDir;
    };
    script = ''
      if ${lib.getExe cfg.package} admin user list --admin | grep -Eq '^[0-9]+[[:space:]]+lux[[:space:]]'; then
        echo "lux exists"
        exit 0
      fi
      ${lib.getExe cfg.package} admin user create --admin --username lux --email lux@forgejo.${domain} \
        --random-password >/dev/null
      echo "created admin user lux (password random, not stored)"
    '';
  };
}
