# The one legion-local watcher: homelab reachability, low disk and failed user units, every 10 minutes, no model.
# Logic: legion-watch.sh; legion-watch-test.sh tests it without a build.
# Dry run: LEGION_WATCH_DRY_RUN=1 legion-watch. Rollback: systemctl --user disable --now legion-watch.timer
# Its Telegram secret is bound in configuration.nix (age.secrets.homelab-telegram).
{
  lib,
  pkgs,
  osConfig,
  ...
}: let
  # The package homelab builds too: one formatter for every alert.
  statusbot = import ../homelab/statusbot-package.nix {inherit pkgs;};

  legion-watch = pkgs.writeShellApplication {
    name = "legion-watch";
    runtimeInputs = with pkgs; [statusbot coreutils curl findutils gawk gnugrep iproute2 libnotify openssh systemd];
    text =
      ''
        HOMELAB_KEY_DEFAULT=${lib.escapeShellArg osConfig.programs.ssh.knownHosts.homelab.publicKey}
        TELEGRAM_ENV_DEFAULT=${lib.escapeShellArg osConfig.age.secrets.homelab-telegram.path}
      ''
      + builtins.readFile ./legion-watch.sh;
  };
in {
  home.packages = [legion-watch];

  systemd.user.services.legion-watch = {
    Unit.Description = "Watch homelab, free disk space and failed user units";
    Service = {
      Type = "oneshot";
      ExecStart = lib.getExe legion-watch;
      TimeoutStartSec = "5min";
    };
  };
  systemd.user.timers.legion-watch = {
    Unit.Description = "Run legion-watch every 10 minutes";
    Timer = {
      OnBootSec = "5min";
      OnUnitActiveSec = "10min";
    };
    Install.WantedBy = ["timers.target"];
  };
}
