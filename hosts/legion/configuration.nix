{
  config,
  lib,
  pkgs,
  inputs,
  ...
}: let
  system = pkgs.stdenv.hostPlatform.system;

  agenixPackage = inputs.agenix.packages.${system}.default;

  tunnelSecretsDir = ../../secrets/wg;

  tunnelNames =
    map (lib.removeSuffix ".age")
    (builtins.attrNames
      (lib.filterAttrs
        (name: type: type == "regular" && lib.hasSuffix ".age" name)
        (builtins.readDir tunnelSecretsDir)));

  tunnelUnits = map (name: "wg-quick-${name}.service") tunnelNames;

  manualTunnels = ["home"];

  buildDirs = [
    ".cache"
    ".direnv"
    ".gradle"
    ".venv"
    ".zig-cache"
    "__pycache__"
    "build"
    "dist"
    "node_modules"
    "result"
    "target"
  ];

  storagebox = lib.importJSON ../storagebox.json;

  u2fKeys = ./u2f_keys;

  nixosCheck = pkgs.writeShellApplication {
    name = "nixos-check";
    runtimeInputs = [pkgs.alejandra pkgs.deadnix pkgs.statix pkgs.nix config.programs.niri.package];
    text = ''
      cd /etc/nixos
      alejandra --check .
      deadnix --fail .
      statix check .
      nix flake check --no-build --all-systems
      # DMS edits config.kdl at runtime (e.g. appends includes), so check it too.
      niri validate -c dotfiles/niri/config.kdl
    '';
  };

  # greetd starts the greeter with only PAM's environment, and the greeter lists
  # sessions from XDG_DATA_DIRS (the module doesn't set it). Put the session data
  # (niri.desktop) on its path rather than rely on pam_env passing it through.
  dmsGreeter = pkgs.symlinkJoin {
    name = "dms-greeter-with-sessions";
    paths = [inputs.dux-greeter.packages.${system}.dms-greeter];
    nativeBuildInputs = [pkgs.makeWrapper];
    postBuild = ''
      wrapProgram $out/bin/dms-greeter \
        --prefix XDG_DATA_DIRS : ${config.services.displayManager.sessionData.desktops}/share
    '';
    meta.mainProgram = "dms-greeter";
  };

  tunnelCli = pkgs.writeShellApplication {
    name = "tunnel";
    runtimeInputs = [pkgs.age agenixPackage pkgs.systemd];
    text = ''
      set -euo pipefail

      dir=/etc/nixos/secrets
      key="$HOME/.ssh/id_ed25519"

      usage() {
        cat <<'USAGE'
      tunnel — manage wireguard tunnels

        tunnel list                 list tunnels and their state
        tunnel up <name>            bring a tunnel up
        tunnel down <name>          take a tunnel down
        tunnel restart <name>       restart a tunnel
        tunnel add <name> <config>  encrypt a new config
        tunnel edit <name>          open an existing one in $EDITOR
        tunnel show <name>          print the decrypted config
        tunnel rm <name>            remove a tunnel

      up, down and restart need no password — see the polkit rule in
      configuration.nix. Tunnels also start on their own at boot.

      add, edit and rm need a rebuild afterwards:
        nh os switch
      USAGE
      }

      require_tunnel() {
        [ -n "''${1-}" ] || { echo "usage: tunnel $2 <name>" >&2; exit 1; }
        [ -e "$dir/wg/$1.age" ] || { echo "no such tunnel: $1" >&2; exit 1; }
      }

      case "''${1-}" in
        list)
          for f in "$dir"/wg/*.age; do
            [ -e "$f" ] || continue
            n=$(basename "$f" .age)
            printf '%-16s %s\n' "$n" "$(systemctl is-active "wg-quick-$n" 2>&1)"
          done
          ;;

        up|down|restart)
          verb=$1
          require_tunnel "''${2-}" "$verb"
          case "$verb" in
            up) systemctl start "wg-quick-$2" ;;
            down) systemctl stop "wg-quick-$2" ;;
            restart) systemctl restart "wg-quick-$2" ;;
          esac
          printf '%-16s %s\n' "$2" "$(systemctl is-active "wg-quick-$2" 2>&1)"
          ;;

        add)
          [ $# -eq 3 ] || { echo "usage: tunnel add <name> <config>" >&2; exit 1; }
          name=$2
          [ ''${#name} -le 15 ] || { echo "name longer than 15 characters — not a valid interface name" >&2; exit 1; }
          [ ! -e "$dir/wg/$name.age" ] || { echo "tunnel $name already exists — use tunnel edit" >&2; exit 1; }
          [ -f "$3" ] || { echo "no such file: $3" >&2; exit 1; }
          age -R "$key.pub" -o "$dir/wg/$name.age" "$3"
          echo "created $dir/wg/$name.age"
          echo "next: git -C /etc/nixos add secrets/wg/$name.age, then rebuild (the flake only sees tracked files)"
          ;;

        edit)
          [ $# -eq 2 ] || { echo "usage: tunnel edit <name>" >&2; exit 1; }
          [ -e "$dir/wg/$2.age" ] || { echo "no such tunnel: $2" >&2; exit 1; }
          (cd "$dir" && RULES=./secrets.nix agenix -e "wg/$2.age" -i "$key")
          echo "next: nh os switch, then tunnel restart $2; commit secrets/wg/$2.age (nixos-agent-switch refuses while it is uncommitted)"
          ;;

        show)
          [ $# -eq 2 ] || { echo "usage: tunnel show <name>" >&2; exit 1; }
          [ -e "$dir/wg/$2.age" ] || { echo "no such tunnel: $2" >&2; exit 1; }
          (cd "$dir" && RULES=./secrets.nix agenix -d "wg/$2.age" -i "$key")
          ;;

        rm)
          [ $# -eq 2 ] || { echo "usage: tunnel rm <name>" >&2; exit 1; }
          [ -e "$dir/wg/$2.age" ] || { echo "no such tunnel: $2" >&2; exit 1; }
          rm "$dir/wg/$2.age"
          echo "removed $2; next: nh os switch, then commit the removal"
          ;;

        *)
          usage
          [ -z "''${1-}" ] && exit 0 || exit 1
          ;;
      esac
    '';
  };
in {
  imports = [
    inputs.dux-shell.nixosModules.default
    inputs.dux-greeter.nixosModules.default
    ./hardware-configuration.nix
    ./agent-maintenance.nix
    ../../modules/agent-nix-trust.nix
  ];

  boot.loader.systemd-boot.enable = true;
  # The ESP is 200M and shared with Windows (~35M), so keep few generations and small initrds.
  boot.loader.systemd-boot.configurationLimit = 3;
  boot.initrd.compressor = "xz";
  boot.initrd.compressorArgs = ["-9e" "--check=crc32"];
  boot.loader.efi.canTouchEfiVariables = true;
  boot.kernelPackages = pkgs.linuxPackages_latest;
  # The firmware starts CPU 0 about 2 s behind the other cores, so the kernel drops the TSC for the slow HPET.
  # The patch moves the cores together at boot. It means a local kernel build on every kernel update.
  boot.kernelPatches = [
    {
      name = "tsc-directsync";
      patch = ./tsc-directsync.patch;
    }
  ];
  boot.kernelParams = ["tsc=directsync"];

  boot.extraModulePackages = with config.boot.kernelPackages; [
    (v4l2loopback.overrideAttrs (old: {
      postInstall = (old.postInstall or "") + "rm -f $out/lib/modules/*/modules.*";
    }))
  ];

  boot.kernelModules =
    [
      "xt_TPROXY"
      "xt_socket"
      "xt_mark"
      "iptable_mangle"
      "nf_tproxy_ipv4"
      "v4l2loopback"
    ]
    ++ lib.optionals config.hardware.nvidia.enabled ["nvidia" "nvidia_modeset" "nvidia_drm"];

  boot.extraModprobeConfig = ''
    options v4l2loopback devices=1 video_nr=10 card_label="OBS Cam" exclusive_caps=1

    options nvidia_modeset vblank_sem_control=0

    options rtw89_pci disable_aspm_l1=y disable_aspm_l1ss=y disable_clkreq=y
    options rtw89_core disable_ps_mode=y
  '';

  security.rtkit.enable = true;
  services.pipewire = {
    enable = true;
    alsa.enable = true;
    alsa.support32Bit = true;
    pulse.enable = true;
  };

  hardware.bluetooth.enable = true;

  users.groups.lenovoctl = {};

  systemd.tmpfiles.rules = [
    "z /sys/bus/platform/drivers/ideapad_acpi/*/conservation_mode 0664 root lenovoctl - -"
  ];

  services.printing.enable = true;

  services.udev.packages = [pkgs.yubikey-personalization pkgs.brightnessctl];
  # The key's smart-card side (OATH codes, PIV) goes through pcscd; FIDO2 and
  # sudo don't need it, but ykman warns on every call without it.
  services.pcscd.enable = true;

  security.pam.u2f.settings = {
    authfile = "${u2fKeys}";
    origin = "pam://legion";
    appid = "pam://legion";
    cue = true;
  };
  security.pam.services.sudo.u2f.enable = true;
  # login is the stack the DMS lock screen authenticates against (via
  # lockPamExternallyManaged in home.nix) and the greeter's greetd service
  # substacks it, so the YubiKey works at both without a u2f flag on greetd
  # (that would ask for the touch twice).
  security.pam.services.login.u2f.enable = true;
  security.pam.services.polkit-1.u2f.enable = true;

  # Holds only the YubiKey's SSH key, forwarded to homelab, where pam_rssh
  # takes a touch for sudo.
  programs.ssh.startAgent = true;
  systemd.user.services.ssh-add-yubikey = {
    description = "Load the YubiKey SSH key into the agent";
    after = ["ssh-agent.service"];
    requires = ["ssh-agent.service"];
    wantedBy = ["default.target"];
    unitConfig.ConditionPathExists = "%h/.ssh/id_ed25519_sk";
    environment.SSH_AUTH_SOCK = "%t/ssh-agent";
    serviceConfig = {
      Type = "oneshot";
      ExecStart = "${config.programs.ssh.package}/bin/ssh-add %h/.ssh/id_ed25519_sk";
    };
  };
  services.fwupd.enable = true;
  services.udisks2.enable = true;
  services.gvfs.enable = true;
  services.libinput.enable = true;

  services.upower.enable = true;

  # niri binds the key to DMS's power menu (dotfiles/niri/config.kdl).
  services.logind.settings.Login.HandlePowerKey = "ignore";

  services.xserver.videoDrivers = ["amdgpu" "nvidia"];

  hardware.graphics = {
    enable = true;
    enable32Bit = true;
    extraPackages = with pkgs; [
      nvidia-vaapi-driver
    ];
  };

  hardware.nvidia = {
    modesetting.enable = true;
    powerManagement.enable = true;
    powerManagement.finegrained = false;
    open = true;
    nvidiaSettings = true;
    # NVIDIA/open-gpu-kernel-modules#1542: after a failed mapping insert the driver loops forever with its lock held, and
    # the desktop hangs until a reboot (18 and 21 Dec 2026, Blender). Once a release has the fix, this patch
    # no longer applies and the build stops: then delete it and go back to plain `stable`.
    package = let
      stable = config.boot.kernelPackages.nvidiaPackages.stable;
    in
      stable // {open = stable.open.overrideAttrs (old: {patches = (old.patches or []) ++ [./nvidia-open-1542.patch];});};
  };

  hardware.nvidia.prime = {
    nvidiaBusId = "PCI:1:0:0";
    amdgpuBusId = "PCI:6:0:0";
  };

  # DDC/CI brightness for the external monitor (DMS opens /dev/i2c-* itself).
  hardware.i2c.enable = true;

  environment.sessionVariables = lib.mkMerge [
    {
      # NIXOS_OZONE_WL only reaches Electron apps wrapped by nixpkgs; the hint
      # also covers AppImages such as T3 Code.
      ELECTRON_OZONE_PLATFORM_HINT = "auto";
      NIXOS_OZONE_WL = "1";
      MOZ_ENABLE_WAYLAND = "1";
      __GL_SHADER_DISK_CACHE_SKIP_CLEANUP = "1";
    }
    # specialisation is empty inside on-the-go, where the iGPU drives the display.
    (lib.mkIf (config.specialisation != {}) {
      GBM_BACKEND = "nvidia-drm";
      __GLX_VENDOR_LIBRARY_NAME = "nvidia";
      LIBVA_DRIVER_NAME = "nvidia";
      NVD_BACKEND = "direct";
    })
  ];

  specialisation = {
    on-the-go.configuration = {
      system.nixos.tags = ["on-the-go"];
      hardware.nvidia = {
        prime.offload.enable = lib.mkForce true;
        prime.offload.enableOffloadCmd = lib.mkForce true;
        powerManagement.finegrained = lib.mkForce true;
      };
      environment.sessionVariables.LIBVA_DRIVER_NAME = "radeonsi";
      # Same initrd as the main entry (only nvidia options differ, and nvidia loads after the initrd),
      # so the ESP holds one initrd per generation instead of two.
      boot.initrd.systemd.contents."/etc/modprobe.d/nixos.conf".source = lib.mkForce config.environment.etc."modprobe.d/nixos.conf".source;
    };

    # The open driver, for games on NVK. The main entry stays on NVIDIA's: pick that one if this gives no picture.
    nouveau.configuration = {
      system.nixos.tags = ["nouveau"];
      services.xserver.videoDrivers = lib.mkForce ["modesetting"];
      boot.extraModulePackages = [(config.boot.kernelPackages.callPackage ./nouveau-nvk.nix {})];
      boot.kernelModules = ["nouveau"];
      # Both would take the card before Nouveau does.
      boot.blacklistedKernelModules = ["nova_core" "nvidiafb"];
      # The main entry's initrd, for the same reason as in on-the-go. It loads no graphics driver.
      system.build.initialRamdisk = lib.mkForce config.system.build.initialRamdisk;
      # The mouse pointer lags in Nouveau's cursor plane, so niri draws it. Read by dotfiles/niri/config.kdl.
      environment.etc."niri/nouveau.kdl".text = ''
        debug {
            disable-cursor-plane
        }
      '';
    };
  };

  fileSystems."/run/media/gamedisk" = {
    device = "/dev/disk/by-label/Games";
    fsType = "ntfs";
    options = ["nofail" "x-gvfs-show" "uid=1000" "gid=1000" "umask=000" "exec"];
  };

  networking.hostName = "legion";
  networking.networkmanager.enable = true;
  # Wi-Fi power save made idle gateway ping spike to 118 ms (avg 20 ms vs 15 ms under load).
  networking.networkmanager.wifi.powersave = false;
  # The phone on the home LAN: LocalSend (53317, UDP for discovery) and T3 Code's network access (3773). Only the
  # physical links and only from the home subnet, so another Wi-Fi does not reach them unless it uses the same range.
  # Away from home the phone goes through T3 Connect. The firewall flushes nixos-fw on reload, so no stop commands.
  networking.firewall.extraCommands = lib.concatMapStrings (link: ''
    iptables -w -A nixos-fw -i ${link} -s 192.168.1.0/24 -p tcp -m multiport --dports 3773,53317 -j nixos-fw-accept
    iptables -w -A nixos-fw -i ${link} -s 192.168.1.0/24 -p udp --dport 53317 -j nixos-fw-accept
  '') ["wlp4s0" "eno1"];

  networking.wg-quick.interfaces = lib.genAttrs tunnelNames (name: {
    configFile = config.age.secrets.${name}.path;
    autostart = !(builtins.elem name manualTunnels);
  });
  # Every resolvconf update (each tunnel, each NetworkManager change) try-restarts
  # nscd; at boot that beats the default 5-in-10s limit and leaves nscd failed.
  systemd.services.nscd.startLimitBurst = 30;

  nix.distributedBuilds = true;
  nix.buildMachines = [
    {
      hostName = "homelab.rakhmatullin.dev";
      sshUser = "lux";
      sshKey = "/home/lux/.ssh/id_ed25519";
      protocol = "ssh-ng";
      system = "x86_64-linux";
      # One at a time: parallel builds ran homelab out of memory.
      maxJobs = 1;
      speedFactor = 2;
      supportedFeatures = ["nixos-test" "benchmark" "big-parallel" "kvm"];
    }
  ];

  nix.settings = {
    # lux is NOT a trusted user here, nor on homelab (modules/agent-nix-trust.nix asserts it on both):
    # a trusted user is root-equivalent through the nix daemon (it can pre-register store paths with
    # arbitrary content and set daemon options), which would void the YubiKey touch of
    # nixos-agent-switch. Legion's daemon trusts homelab's store through the remote builder
    # (lux@homelab) and the harmonia signature below, so a trusted lux on homelab would be the same
    # hole. Untrusted lux still builds, evaluates, runs nix develop and uses the configured
    # substituters, builders and signature checks; it cannot add unsigned, non-content-addressed
    # paths. Consequence for the remote builder: copying a legion-built, unsigned input to homelab as
    # an untrusted user fails ("lacks a signature by a trusted key"); see the signing owner step in
    # the agent-switch plan.
    trusted-users = lib.mkForce ["root"];
    builders-use-substitutes = true;
    connect-timeout = 3;
    extra-substituters = ["https://cache.rakhmatullin.dev"];
    extra-trusted-public-keys = ["cache.rakhmatullin.dev-1:ysIIVJpZZyE3gdeJ542ooRjC6iYqkbawCN93gpSsek4="];
  };

  programs.ssh.knownHosts.homelab = {
    hostNames = ["homelab.rakhmatullin.dev" "192.168.1.10" "10.100.0.1"];
    publicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIItAd+Zf3tM9hJbLr+QnBLmcJWB0JFzw9Al8zWLvzepq";
  };

  programs.ssh.extraConfig =
    ''
      Host homelab homelab.rakhmatullin.dev
        HostName homelab.rakhmatullin.dev
        User lux
        ConnectTimeout 3
        ForwardAgent yes
    ''
    + ''
      Host storagebox
        HostName ${storagebox.legion.host}
        User ${storagebox.legion.user}
        Port 23
    '';

  programs.ssh.knownHosts.storagebox = {
    hostNames = ["[${storagebox.legion.host}]:23"];
    publicKey = storagebox.hostKey;
  };

  security.polkit.extraConfig =
    ''
      polkit.addRule(function(action, subject) {
        var units = ${builtins.toJSON tunnelUnits};
        if (action.id == "org.freedesktop.systemd1.manage-units" &&
            units.indexOf(action.lookup("unit")) >= 0 &&
            ["start", "stop", "restart"].indexOf(action.lookup("verb")) >= 0 &&
            subject.user == "lux") {
          return polkit.Result.YES;
        }
      });
    ''
    # inhibitsSleep runs the laptop backup under systemd-inhibit; a service has no
    # session to ask for the password in, so lux may take a sleep lock without one.
    + ''
      polkit.addRule(function(action, subject) {
        if (action.id == "org.freedesktop.login1.inhibit-block-sleep" && subject.user == "lux") {
          return polkit.Result.YES;
        }
      });
    '';

  age.identityPaths = ["/home/lux/.ssh/id_ed25519"];

  age.secrets =
    lib.genAttrs tunnelNames (name: {
      file = tunnelSecretsDir + "/${name}.age";
    })
    // lib.genAttrs ["syncthing-cert" "syncthing-key" "restic"] (name: {
      file = ../../secrets/legion + "/${name}.age";
      owner = "lux";
    })
    # legion-watch.nix's Telegram leg: the homelab bot's env file, bound here too (same file, same recipients).
    // {
      homelab-telegram = {
        file = ../../secrets/homelab/telegram.age;
        owner = "lux";
      };
    };

  services.syncthing = {
    enable = true;
    user = "lux";
    group = "users";
    dataDir = "/home/lux";
    configDir = "/home/lux/.config/syncthing";
    cert = config.age.secrets.syncthing-cert.path;
    key = config.age.secrets.syncthing-key.path;
    settings = {
      options = {
        globalAnnounceEnabled = false;
        relaysEnabled = false;
        natEnabled = false;
        urAccepted = -1;
      };
      devices.homelab = {
        id = "L53YR5L-AMCVGBF-JGDVO4Y-P5DRG3F-H2SVGI6-6X4SVM5-FKX5KOD-VTB2LA4";
        # The LAN, then the home tunnel (homelab trusts its interface) when away.
        addresses = ["tcp://192.168.1.10:22000" "tcp://10.100.0.1:22000"];
      };
      folders = {
        documents = {
          path = "/home/lux/Documents";
          devices = ["homelab"];
          ignorePatterns = map (dir: "(?d)${dir}") (buildDirs ++ [".git"]); # restic has the repos whole
        };
        downloads = {
          path = "/home/lux/Downloads";
          devices = ["homelab"];
        };
      };
    };
  };

  services.restic.backups.laptop = {
    user = "lux";
    repository = "sftp:storagebox:restic";
    passwordFile = config.age.secrets.restic.path;
    initialize = true;
    inhibitsSleep = true;
    paths =
      map (p: "/home/lux/${p}") [
        "Documents"
        "Pictures"
        "Notes"
        ".ssh"
        ".config/dms"
        ".local/state/dms"
        ".agents"
        ".t3/scratch"
        # The retired dispatcher's data, an archive now. Nothing recreates these two directories: when they move, drop
        # the lines in the same commit (a missing path is skipped with one log line, not an error).
        ".local/share/dispatcher/snapshots"
        ".local/state/dispatcher"
        # Dumps of the docker volumes, made before docker went; same rule as above.
        ".local/share/docker-volume-dumps-2026-12-22"
        # Kept nowhere else. Left out on purpose: transcripts (owner decision DP-7), ~/attic (removed things stay on this
        # disk) and the browser site data (2.5 GB).
        ".claude.json"
        ".claude/settings.json"
        ".claude/hooks"
        ".claude/agents"
        ".claude/projects/*/memory"
        ".t3/userdata/attachments"
        ".t3/userdata/*settings.json"
        ".t3/userdata/keybindings.json"
        ".local/share/atuin"
        ".config/zen/*/bookmarkbackups"
        ".config/zen/*/places.sqlite*"
        ".config/zen/*/logins.db*"
        ".config/zen/*/key4.db*"
        ".config/zen/*/zen-sessions.jsonlz4"
        ".barony/save*"
        ".config/unity3d*"
        ".local/share/ElyPrismLauncher/instances/*/minecraft/saves"
      ]
      ++ ["/etc/nixos"];
    # Path-anchored: a bare "*.lock" would also drop every Cargo.lock/flake.lock under Documents.
    exclude =
      buildDirs
      ++ [
        "/home/lux/.local/state/dispatcher/*.lock"
        "/home/lux/.local/state/dispatcher/test-python-env"
        "/home/lux/.t3/scratch/**/.playwright-mcp"
      ];
    timerConfig = {
      OnCalendar = "daily";
      Persistent = true;
      RandomizedDelaySec = "1h";
    };
    pruneOpts = ["--keep-daily 7" "--keep-weekly 4" "--keep-monthly 6"];
    runCheck = true;
    backupCleanupCommand = ''
      if [ "$SERVICE_RESULT" = success ]; then
        date +%s | ${pkgs.openssh}/bin/ssh homelab 'cat > /var/lib/statusbot-inbox/legion' || true
      fi
    '';
  };

  systemd.services.restic-backups-laptop.unitConfig.OnFailure = ["notify-desktop@%N.service"];

  systemd.services."notify-desktop@" = {
    description = "Tell the desktop that %i failed";
    environment.DBUS_SESSION_BUS_ADDRESS = "unix:path=/run/user/1000/bus";
    serviceConfig = {
      Type = "oneshot";
      User = "lux";
      ExecStart = "${pkgs.libnotify}/bin/notify-send -u critical -a \"Backup\" -i material:error \"Backup failed\" \"Details: journalctl -u %i\"";
    };
  };

  # /home is small and full; the /nix partition has room. Large folders that can be made again live here, linked from ~.
  systemd.tmpfiles.settings."10-space"."/nix/space".d = {
    user = "lux";
    group = "users";
    mode = "0700";
  };

  systemd.tmpfiles.settings."10-notes"."/home/lux/Notes".d = {
    user = "lux";
    group = "users";
    mode = "0755";
  };
  # DMS creates this only on its first run; restic skips a missing path without an error.
  systemd.tmpfiles.settings."10-dms-state"."/home/lux/.local/state/dms".d = {
    user = "lux";
    group = "users";
    mode = "0755";
  };
  systemd.tmpfiles.settings."10-t3-scratch" = lib.genAttrs ["/home/lux/.t3" "/home/lux/.t3/scratch"] (_: {
    d = {
      user = "lux";
      group = "users";
      mode = "0755";
    };
  });

  systemd.services.photos-backup = {
    description = "Copy homelab's photo backup repository";
    path = [pkgs.rsync pkgs.openssh];
    unitConfig = {
      RequiresMountsFor = "/run/media/gamedisk";
      OnFailure = ["notify-desktop@%N.service"];
    };
    serviceConfig = {
      Type = "oneshot";
      User = "lux";
      ExecStartPre = "${pkgs.coreutils}/bin/mkdir -p /run/media/gamedisk/Backups/photos";
      # NTFS can't hold owners or modes, so -a would fail.
      ExecStart = "${pkgs.rsync}/bin/rsync -rlt lux@192.168.1.10:/var/backup/photos/ /run/media/gamedisk/Backups/photos/";
    };
  };
  systemd.timers.photos-backup = {
    wantedBy = ["timers.target"];
    timerConfig = {
      OnCalendar = "weekly";
      Persistent = true;
      RandomizedDelaySec = "1h";
    };
  };

  fileSystems."/mnt/media" = {
    device = "192.168.1.10:/srv/media";
    fsType = "nfs";
    options = [
      "nfsvers=4.2"
      "noauto"
      "x-systemd.automount"
      "x-systemd.idle-timeout=600"
      "x-systemd.mount-timeout=10"
      "soft"
      "timeo=50"
      "retrans=2"
    ];
  };

  # The one session; niri brings its own portal config (xdg.portal.config.niri)
  # and makes itself the default session.
  programs.niri.enable = true;
  # File pickers through the gtk portal instead of pulling Nautilus in for
  # xdg-desktop-portal-gnome's chooser.
  programs.niri.useNautilus = false;
  # niri enables gnome-keyring (Secret portal), whose
  # gcr agent would clash with programs.ssh.startAgent, which holds the
  # YubiKey key.
  services.gnome.gcr-ssh-agent.enable = false;
  # The nvidia driver's heap keeps freed buffers, which can pin ~1 GiB of VRAM
  # in a Wayland compositor. The wiki's mitigation applies only to a process
  # named niri (niri wiki: Nvidia, "High VRAM usage fix"); the greeter's niri
  # matches too.
  environment.etc."nvidia/nvidia-application-profiles-rc.d/50-limit-free-buffer-pool-in-wayland-compositors.json".text = builtins.toJSON {
    rules = [
      {
        pattern = {
          feature = "procname";
          matches = "niri";
        };
        profile = "Limit Free Buffer Pool On Wayland Compositors";
      }
    ];
    profiles = [
      {
        name = "Limit Free Buffer Pool On Wayland Compositors";
        settings = [
          {
            key = "GLVidHeapReuseRatio";
            value = 0;
          }
        ];
      }
    ];
  };
  # DMS from upstream's flake. Its user service is bound to niri.service; it
  # brings Restart=on-failure, and the niri media and lock keys go through it.
  programs.dank-material-shell = {
    enable = true;
    systemd.enable = true;
    systemd.target = "niri.service";
  };

  # The DMS greeter, in its own niri. It copies lux's DMS settings, session and
  # colours into /var/lib/dms-greeter when greetd starts, so wallpaper and theme
  # follow the desktop after the next boot or greetd restart. Login goes through
  # PAM greetd, which substacks login (YubiKey and keyring, above).
  programs.dms-greeter = {
    enable = true;
    package = dmsGreeter;
    compositor.name = "niri";
    configHome = "/home/lux";
  };

  fonts.packages = with pkgs; [
    nerd-fonts.iosevka
    (iosevka-bin.override {variant = "Aile";})
    (iosevka-bin.override {variant = "Etoile";})
    noto-fonts-color-emoji
  ];

  fonts.fontconfig.defaultFonts = {
    sansSerif = ["Iosevka Aile"];
    serif = ["Iosevka Etoile"];
    monospace = ["Iosevka Nerd Font Mono"];
    emoji = ["Noto Color Emoji"];
  };

  # The platform profile stays "balanced" otherwise, which caps CPU/GPU power on the Legion.
  programs.gamemode = {
    enable = true;
    settings.custom = {
      start = "${pkgs.power-profiles-daemon}/bin/powerprofilesctl set performance";
      end = "${pkgs.power-profiles-daemon}/bin/powerprofilesctl set balanced";
    };
  };
  programs.gamescope.enable = true;

  programs.steam = {
    enable = true;
    remotePlay.openFirewall = true;
    dedicatedServer.openFirewall = true;
  };

  programs.wireshark = {
    enable = true;
    package = pkgs.wireshark;
  };

  # DMS Quick Capture's screen recording backend (needs its capability wrapper).
  programs.gpu-screen-recorder.enable = true;

  # The daemon behind DMS's Phone Connect plugin; opens 1714-1764 for the phone.
  programs.kdeconnect.enable = true;
  # The launcher's file search (DMS's dux-search check).
  programs.dux-search.enable = true;

  # The greeter's niri includes this file; without it the greeter takes the
  # cursor from DMS's cursorSettings, which is empty until a theme is picked
  # in Settings → Cursor.
  environment.etc."greetd/niri_overrides.kdl".text = ''
    cursor {
        xcursor-theme "Bibata-Original-Classic"
        xcursor-size 24
    }
  '';

  environment.systemPackages = [
    # The greeter's cursor (greetd/niri_overrides.kdl) is looked up in
    # /run/current-system/sw/share/icons.
    pkgs.bibata-cursors
    pkgs.nix-output-monitor
    pkgs.nixd

    pkgs.age
    agenixPackage
    pkgs.pam_u2f
    pkgs.wireguard-tools
    tunnelCli
    nixosCheck
    pkgs.brightnessctl
    # DMS Quick Capture runs `file -b` to validate every image it opens.
    pkgs.file

    # niri starts it on demand for X11 clients.
    pkgs.xwayland-satellite

    pkgs.ntfs3g
    pkgs.neovim-unwrapped
    pkgs.claude-code
    pkgs.codex
  ];

  programs.nh.flake = "/etc/nixos";
  # 16 generations in 5 days filled /nix; keep the last 3 and nothing older than 2 days.
  programs.nh.clean.extraArgs = lib.mkForce "--keep 3 --keep-since 2d";
  programs.nh.clean.dates = "daily";

  # Swap sat full at the default 50%. Recommended tuning for swap on zram:
  # https://wiki.archlinux.org/title/Zram#Optimizing_swap_on_zram
  zramSwap.memoryPercent = 100;
  boot.kernel.sysctl = {
    "vm.swappiness" = 180;
    "vm.page-cluster" = 0;
  };

  boot.tmp.cleanOnBoot = true;

  # Without a cap the journal grew to gigabytes.
  services.journald.settings.Journal = {
    SystemMaxUse = "300M";
    MaxRetentionSec = "3month";
  };

  # Free space during a build instead of dying at zero: below 5 GiB free the
  # daemon collects garbage until 15 GiB are free.
  nix.settings.min-free = 5 * 1024 * 1024 * 1024;
  nix.settings.max-free = 15 * 1024 * 1024 * 1024;

  nixpkgs.overlays = [
    inputs.claude-code.overlays.default
  ];

  # The docker group is root without a password, so it would void the YubiKey touch of nixos-agent-switch.
  assertions = [
    {
      assertion = !(builtins.elem "docker" config.users.users.lux.extraGroups || builtins.elem "lux" (config.users.groups.docker.members or []));
      message = "lux must not be in the docker group: it is root-equivalent.";
    }
  ];

  users.users.lux = {
    extraGroups = ["networkmanager" "wheel" "video" "i2c" "lenovoctl" "wireshark"];
    linger = true;
  };

  system.stateVersion = "25.11";
}
