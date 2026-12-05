# Deploy of an owner-approved commit on homelab (migration step 4.4).
#
# An agent (lux, over ssh) starts one root unit:
#   systemctl start --no-ask-password nixos-approved-deploy@<40-hex commit>.service
# It deploys that nixos-btw commit only when the owner signed a C5 plan that pins it and names this
# unit instance as a target, at most once. The new system is only activated (switch-to-configuration
# test) and probed; the profile and the boot default move after the probes pass, else the run rolls
# back. A reboot before that boots the previous system, and nixos-approved-deploy-unverified.service
# reports the left-over marker. Result: /var/lib/nixos-approved-deploy/last.json (runs that passed
# the gate; every run is in runs/ and history.jsonl). deploy-homelab (legion, sudo touch) stays as the
# other way in, also for changes the probes refuse on purpose (lux's authorized keys, a removed IPv4
# address, sshd off port 22).
#
# Trust model (lux, i.e. every agent, and the gateway's user are untrusted):
#  - the gate is `dispatcher-gateway-approved check [--consume] --require-target
#    service:nixos-approved-deploy@<sha>.service`, run as root: it checks the owner's passkey signature
#    against the root-owned pinned file. A plan that pins the commit without that target (a legion
#    deploy) does not deploy homelab. The polkit rule only lets lux start the unit;
#  - polkit cannot see the job mode of that start (systemd passes it only the unit and the verb), so lux
#    can add --job-mode=flush and cancel every queued job, a switch's or a rollback's too. That is
#    sabotage only (a partial activation, which the probes and the rollback's one retry meet; units may
#    keep running other binaries than the profile says while the probes pass), no escalation. The
#    legion unit's rule (hosts/legion/agent-switch.nix) has the same property;
#  - root never runs git on lux's repositories: lux's git (setpriv, empty environment) only writes a pack
#    to a pipe, and root's git parses that stream (`index-pack --strict`, capped input and memory) into
#    a fresh repository of its own. Objects are content-addressed, so a lying source can only make the
#    run fail;
#  - inputs locked to bare repositories of this host (approvedDeploy.localInputs) are imported the same
#    way into root mirrors. The evaluating user's git rewrites their ssh URL to the mirror (url.insteadOf),
#    which leaves the approved flake.lock untouched: nix still checks the locked narHash
#    (`--override-input` would not);
#  - the evaluation runs as approved-deploy-eval, a system user that is neither lux nor trusted by nix and
#    reads no secrets, with a fresh HOME and caches each run: committed Nix code cannot copy a root-only
#    path into the store, and nothing lux does can influence it. Root only realises the printed .drv;
#  - the approval is consumed after a successful build and before the switch.
#
# Kill switch: approvedDeploy.enable = false, applied with deploy-homelab.
# A switch to a commit that changes this unit runs the NEW ExecStopPost for the running instance: keep the
# marker (unverified.json), snapshot and run record formats compatible.
# Logic: approved-deploy.sh; its dry run: approved-deploy-test.sh.
{
  config,
  lib,
  pkgs,
  ...
}: let
  cfg = config.approvedDeploy;
  stateDir = "/var/lib/nixos-approved-deploy";
  unitPrefix = "nixos-approved-deploy";
  approval = config.services.dispatcher-gateway.approval;
  repo = approval.approvedRepos.${cfg.repoName};

  # How long ExecStopPost waits for the run lock.
  lockWaitSec = 120;
  # The longest one activation with its probes may take: the switch (and its kill delay), the settle
  # time, the probe window and one whole probe round on top.
  attemptSec = t:
    t.switchSec + 30 + t.settleSec + t.probeSec + lib.length (lib.attrNames cfg.probes) * (t.probeCommandSec + 10);
  # ExecStopPost at worst: the lock, the rollback and its one retry, the profile and boot default
  # (nix-env 70 s, boot and its kill delay), and a margin.
  stopBudgetSec = lockWaitSec + 2 * attemptSec cfg.timeouts + 70 + cfg.timeouts.bootSec + 30 + 180;
  # What a run must still have after the build (the same sum as `reserve` in approved-deploy.sh).
  switchReserveSec = t: t.switchSec + 30 + t.settleSec + t.probeSec + 10 + 60 + t.bootSec + 30 + 60;

  # What every probe script may use; they run with the unit's PATH, $SNAP (the state before the
  # switch), $SYSTEM (the system being verified), $AUTHORIZED_KEYS and $SSHD_CONFIG.
  probeLib = ''
    failed_units() { systemctl list-units --state=failed --plain --no-legend --no-pager | awk 'NF {print $1}' | sort -u; }
    default_route4() { ip -4 route show default | grep -c . || true; }
    default_route6() { ip -6 route show default | grep -c . || true; }
    ipv4_addresses() { ip -4 -o addr show | awk '{sub(/\/.*/, "", $4); print $4}' | sort -u; }
    # Units failed now that were not failed before the switch and are not allowed to fail.
    new_failed_units() {
      failed_units | { grep -vxFf "$SNAP/failed-before" || true; } |
        { grep -vxFf ${pkgs.writeText "approved-deploy-allowed-failed" (lib.concatMapStrings (u: u + "\n") cfg.allowedFailedUnits)} || true; }
    }
  '';
  probeScript = name: p:
    pkgs.writeShellApplication {
      name = "probe-${name}";
      # Not every probe uses every helper.
      excludeShellChecks = ["SC2329"];
      text = probeLib + p.script;
    };
  probeDir = pkgs.linkFarm "approved-deploy-probes" (lib.mapAttrsToList (name: p: {
      inherit name;
      path = lib.getExe (probeScript name p);
    })
    cfg.probes);

  localInputsJson = builtins.toJSON (lib.listToAttrs (lib.mapAttrsToList (name: i: {
      name = i.url;
      value = {
        inherit name;
        inherit (i) path;
      };
    })
    cfg.localInputs));

  settings = {
    STATE = stateDir;
    PROFILE = "/nix/var/nix/profiles/system";
    CURRENT_SYSTEM = "/run/current-system";
    STORE_DIR = builtins.storeDir;
    # The wrapper of the running (root-managed) system: it fixes the gateway's state directory and configuration.
    VERIFIER = "/run/current-system/sw/bin/dispatcher-gateway-approved";
    REPO_NAME = cfg.repoName;
    REPO_PATH = repo.path;
    SOURCE_USER = cfg.user;
    EVAL_USER = cfg.evalUser;
    ATTR = "nixosConfigurations.${cfg.hostName}.config.system.build.toplevel";
    HOST_NAME = cfg.hostName;
    UNIT_PREFIX = unitPrefix;
    NOTIFY_TEMPLATE = cfg.notifyTemplate;
    LOCAL_INPUTS = localInputsJson;
    HOMELAB_HOSTS = builtins.toJSON cfg.localHostNames;
    PROBE_DIR = "${probeDir}";
    EMPTY_NIX_CONF = "${pkgs.writeText "approved-deploy-empty-nix.conf" ""}";
    AUTHORIZED_KEYS = "/etc/ssh/authorized_keys.d/${cfg.user}";
    SSHD_CONFIG = "/etc/ssh/sshd_config";
    RUN_TIMEOUT = cfg.timeouts.runSec;
    CHECK_TIMEOUT = cfg.timeouts.checkSec;
    IMPORT_TIMEOUT = cfg.timeouts.importSec;
    EVAL_TIMEOUT = cfg.timeouts.evalSec;
    BUILD_TIMEOUT = cfg.timeouts.buildSec;
    SWITCH_TIMEOUT = cfg.timeouts.switchSec;
    BOOT_TIMEOUT = cfg.timeouts.bootSec;
    PROBE_TIMEOUT = cfg.timeouts.probeSec;
    PROBE_CMD_TIMEOUT = cfg.timeouts.probeCommandSec;
    PROBE_INTERVAL = cfg.timeouts.probeIntervalSec;
    SETTLE = cfg.timeouts.settleSec;
    LOCK_WAIT = lockWaitSec;
    MAX_PACK_BYTES = cfg.maxPackBytes;
    IMPORT_MEM_BYTES = cfg.importMemoryBytes;
    KEEP_RUNS = cfg.keepRuns;
  };

  package = pkgs.writeShellApplication {
    name = unitPrefix;
    # Single-quoted jq programs use jq's own $variables.
    excludeShellChecks = ["SC2016"];
    runtimeInputs = with pkgs; [
      config.nix.package
      config.systemd.package
      coreutils
      curl
      diffutils
      findutils
      gawk
      git
      gnugrep
      gnused
      iproute2
      jq
      nvd
      util-linux
    ];
    text =
      lib.concatStrings (lib.mapAttrsToList (n: v: "${n}=${lib.escapeShellArg (toString v)}\n") settings)
      + builtins.readFile ./approved-deploy.sh;
  };

  seconds = default: description:
    lib.mkOption {
      type = lib.types.ints.positive;
      inherit default description;
    };

  unitActive = unit: ''
    systemctl is-active --quiet ${unit} || { echo "${unit} is not active"; exit 1; }
  '';
in {
  options.approvedDeploy = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "The unit that deploys owner-approved commits. false is the kill switch.";
    };
    user = lib.mkOption {
      type = lib.types.str;
      default = "lux";
      description = "May start the unit; owns the bare repositories the commits are read from.";
    };
    evalUser = lib.mkOption {
      type = lib.types.str;
      default = "approved-deploy-eval";
      description = "System user that evaluates the approved commit.";
    };
    hostName = lib.mkOption {
      type = lib.types.str;
      default = "homelab";
      description = "nixosConfigurations attribute to deploy.";
    };
    repoName = lib.mkOption {
      type = lib.types.str;
      default = "nixos-btw";
      description = "Name in services.dispatcher-gateway.approval.approvedRepos; its bare repository holds the commits.";
    };
    localInputs = lib.mkOption {
      type = lib.types.attrsOf (lib.types.submodule {
        options = {
          url = lib.mkOption {
            type = lib.types.str;
            description = "The exact locked URL in flake.lock.";
          };
          path = lib.mkOption {
            type = lib.types.str;
            description = "The bare repository on this host that URL points at.";
          };
        };
      });
      default.dispatcher = {
        url = "ssh://lux@homelab.rakhmatullin.dev/home/lux/repos/dispatcher.git";
        inherit (approval.approvedRepos.dispatcher) path;
      };
      defaultText = "the dispatcher input and its bare repository";
      description = "Flake inputs locked to bare repositories of this host, by mirror name.";
    };
    lanAddress = lib.mkOption {
      type = lib.types.str;
      description = "This host's LAN address, where agents reach sshd: the sshd probe accepts a listener on it or on every address.";
    };
    localHostNames = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [
        "homelab"
        "homelab.rakhmatullin.dev"
        "homelab.tail9d9e5b.ts.net"
        "192.168.1.10"
        "10.100.0.1"
        "100.68.80.24"
        "localhost"
        "127.0.0.1"
      ];
      description = "Names of this host: a locked git input on one of them must be listed in localInputs.";
    };
    probes = lib.mkOption {
      type = lib.types.attrsOf (lib.types.submodule {
        options.script = lib.mkOption {
          type = lib.types.lines;
          description = ''
            Shell script (errexit, pipefail): exit 0 to pass, non-zero (print the reason) to fail. It sees
            $SNAP (failed-before, state-before, route4-before, route6-before, addr4-before,
            authorized-keys-before: the state before the switch), $SYSTEM (the system being verified),
            $AUTHORIZED_KEYS, $SSHD_CONFIG and the functions failed_units, new_failed_units, default_route4,
            default_route6 and ipv4_addresses.
          '';
        };
      });
      description = "Checks after the switch; polled until all pass, else the run rolls back.";
    };
    allowedFailedUnits = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [];
      description = "Units whose new failure does not fail the probes.";
    };
    notifyTemplate = lib.mkOption {
      type = lib.types.str;
      default = "notify-telegram@";
      description = ''
        Template started as <template>nixos-approved-deploy@<sha>.service after a rollback, and at boot
        when a switch was never verified (its message says the unit failed). "" disables it. A deployed
        or refused run only writes the journal.
      '';
    };
    maxPackBytes = lib.mkOption {
      type = lib.types.ints.positive;
      default = 67108864;
      description = "Largest pack root accepts from the source user.";
    };
    importMemoryBytes = lib.mkOption {
      type = lib.types.ints.positive;
      default = 1073741824;
      description = "Address space of root's git index-pack on that pack.";
    };
    keepRuns = lib.mkOption {
      type = lib.types.ints.positive;
      default = 200;
      description = "Run records kept in runs/.";
    };
    timeouts = {
      runSec = seconds 7200 "The whole run (TimeoutStartSec). The build is cut so that switch, probes and rollback still fit.";
      checkSec = seconds 60 "The approval verifier.";
      importSec = seconds 300 "Reading one commit from a bare repository.";
      evalSec = seconds 1200 "Evaluation (a fresh cache: it fetches the public inputs every run).";
      buildSec = seconds 1800 "Realising the system.";
      switchSec = seconds 1200 "switch-to-configuration test, forward and back.";
      bootSec = seconds 300 "switch-to-configuration boot (the boot loader), forward and back.";
      stopSec = seconds stopBudgetSec "ExecStopPost (TimeoutStopSec): it may roll back, retry and probe.";
      probeSec = seconds 300 "Polling the probes after a switch.";
      probeCommandSec = seconds 60 "One probe.";
      probeIntervalSec = seconds 10 "Between probe rounds.";
      settleSec = seconds 30 "After a switch, before the first probe round.";
    };
    package = lib.mkOption {
      type = lib.types.package;
      default = package;
      readOnly = true;
      internal = true;
      description = "The unit's script.";
    };
    probePackage = lib.mkOption {
      type = lib.types.package;
      default = probeDir;
      readOnly = true;
      internal = true;
      description = "The probe scripts (exposed for the dry run).";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = approval.enable && approval.approvedRepos ? ${cfg.repoName};
        message = "approvedDeploy needs services.dispatcher-gateway.approval with approvedRepos.${cfg.repoName} (the verifier).";
      }
      {
        assertion = cfg.evalUser != cfg.user && cfg.evalUser != "root";
        message = "approvedDeploy.evalUser must be neither root nor approvedDeploy.user.";
      }
      {
        assertion = cfg.probes != {};
        message = "approvedDeploy.probes is empty: a switch could never be verified.";
      }
      {
        assertion = cfg.timeouts.runSec > switchReserveSec cfg.timeouts;
        message = "approvedDeploy.timeouts.runSec leaves no time for a build before the switch (needs more than ${toString (switchReserveSec cfg.timeouts)} s).";
      }
      {
        assertion = cfg.timeouts.stopSec >= stopBudgetSec;
        message = "approvedDeploy.timeouts.stopSec would cut a rollback off (needs at least ${toString stopBudgetSec} s).";
      }
      {
        # The sshd probe cannot see the firewall from the host itself, and expects a daemon.
        assertion = let
          ssh = config.services.openssh;
        in
          ssh.enable && ssh.openFirewall && lib.elem 22 ssh.ports && !ssh.startWhenNeeded;
        message = "approvedDeploy needs sshd running as a service on port 22 with the firewall open (services.openssh: enable, openFirewall, ports 22, startWhenNeeded = false).";
      }
    ];

    # Neither may be a trusted nix user (modules/agent-nix-trust.nix; defining the list replaces its default).
    agentNixTrust.users = [cfg.user cfg.evalUser];

    approvedDeploy.probes = {
      # An active unit is not a reachable sshd: also the listener, the config the new sshd reads and the
      # keys agents log in with.
      sshd.script =
        unitActive "sshd.service"
        + ''
          listening=$(ss -Hltn 'sport = :22' | awk '{print $4}')
          grep -qxE '(0\.0\.0\.0|\*|\[::\]|${lib.escapeRegex cfg.lanAddress}):22' <<<"$listening" ||
            { echo "no listener on port 22 for the LAN: $(echo "$listening" | tr '\n' ' ')"; exit 1; }
          sshd=$(sed -n 's/^ExecStart=[-@:+!]*\([^ ]*\/sshd\)\( .*\)\{0,1\}$/\1/p' "$SYSTEM/etc/systemd/system/sshd.service" | tail -n 1)
          [ -n "$sshd" ] || { echo "no sshd in $SYSTEM/etc/systemd/system/sshd.service"; exit 1; }
          "$sshd" -t -f "$SSHD_CONFIG" || { echo "sshd -t fails"; exit 1; }
          [ -s "$AUTHORIZED_KEYS" ] || { echo "$AUTHORIZED_KEYS is missing or empty"; exit 1; }
          cmp -s "$SNAP/authorized-keys-before" "$AUTHORIZED_KEYS" || { echo "$AUTHORIZED_KEYS changed"; exit 1; }
        '';
      caddy.script = unitActive "caddy.service";
      tailscaled.script = unitActive "tailscaled.service";
      dispatcher-gateway.script =
        unitActive "dispatcher-gateway.service"
        + ''
          code=$(curl -s -m 15 -o /dev/null -w '%{http_code}' http://127.0.0.1:${toString approval.botPort}/healthz) || code=none
          [ "$code" = 200 ] || { echo "gateway /healthz answered $code"; exit 1; }
        '';
      no-new-failed-units.script = ''
        new=$(new_failed_units)
        [ -z "$new" ] || { echo "new failed units: $(echo "$new" | tr '\n' ' ')"; exit 1; }
      '';
      network.script = ''
        missing=$(grep -vxFf <(ipv4_addresses) "$SNAP/addr4-before" || true)
        [ -z "$missing" ] || { echo "IPv4 addresses gone: $(echo "$missing" | tr '\n' ' ')"; exit 1; }
        if [ "$(cat "$SNAP/route4-before")" != 0 ]; then
          [ "$(default_route4)" != 0 ] || { echo "the IPv4 default route is gone"; exit 1; }
        elif [ "$(cat "$SNAP/route6-before")" != 0 ]; then
          [ "$(default_route6)" != 0 ] || { echo "the IPv6 default route is gone"; exit 1; }
        else
          echo "no default route before the switch"
        fi
      '';
      system-running.script = ''
        state=$(systemctl is-system-running) || true
        case $state in
          running) ;;
          degraded)
            new=$(new_failed_units)
            [ -z "$new" ] || { echo "degraded by new failures"; exit 1; }
            ;;
          *)
            echo "system state $state (before: $(cat "$SNAP/state-before"))"
            exit 1
            ;;
        esac
        echo "$state"
      '';
    };

    users.users.${cfg.evalUser} = {
      isSystemUser = true;
      group = cfg.evalUser;
      description = "Evaluates owner-approved commits (nixos-approved-deploy@)";
    };
    users.groups.${cfg.evalUser} = {};

    # Root-owned and world-readable: lux (agents) reads the results, the evaluation user the repositories.
    systemd.tmpfiles.rules = [
      "d ${stateDir} 0755 root root -"
      "d ${stateDir}/runs 0755 root root -"
    ];

    systemd.services."${unitPrefix}@" = {
      description = "Deploy the owner-approved ${cfg.repoName} commit %i, roll back on a failed probe";
      # Start only: the switch this unit performs must never restart or stop it.
      restartIfChanged = false;
      stopIfChanged = false;
      unitConfig.X-StopOnRemoval = false;
      serviceConfig = {
        Type = "oneshot";
        User = "root";
        ExecStart = "${lib.getExe cfg.package} run %i";
        # Rolls back and leaves a result when the run was cut off.
        ExecStopPost = "${lib.getExe cfg.package} stop-post %i";
        TimeoutStartSec = cfg.timeouts.runSec;
        # Bounds ExecStopPost, which may have to roll back and probe.
        TimeoutStopSec = cfg.timeouts.stopSec;
        UMask = "0022";
        Nice = 10;
      };
    };

    # A switch that was never verified (a reboot mid-switch, a rollback cut off) is reported at boot.
    # Nothing is switched or removed. RemainAfterExit: a later switch does not run it again.
    systemd.services."${unitPrefix}-unverified" = {
      description = "Report a switch of ${unitPrefix}@ that was never verified";
      wantedBy = ["multi-user.target"];
      wants = ["network-online.target"];
      after = ["network-online.target"];
      restartIfChanged = false;
      stopIfChanged = false;
      unitConfig.X-StopOnRemoval = false;
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${lib.getExe cfg.package} boot-check";
        UMask = "0022";
      };
    };

    # lux may start an instance named by a full commit id, no password; every other verb and unit stays
    # as it was. The signed approval, checked in the unit, is what allows a deploy.
    security.polkit.enable = true;
    security.polkit.extraConfig = lib.mkAfter ''
      polkit.addRule(function(action, subject) {
        if (action.id == "org.freedesktop.systemd1.manage-units" &&
            subject.user == "${cfg.user}" &&
            action.lookup("verb") == "start" &&
            /^${unitPrefix}@[0-9a-f]{40}\.service$/.test(action.lookup("unit"))) {
          return polkit.Result.YES;
        }
      });
    '';
  };
}
