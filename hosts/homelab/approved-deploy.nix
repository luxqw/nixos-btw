# Deploy of an owner-approved commit on homelab (migration step 4.4).
#
# An agent (lux, over ssh) starts one root unit:
#   systemctl start --no-ask-password nixos-approved-deploy@<40-hex commit>.service
# It deploys that nixos-btw commit only when the owner signed a C5 plan pinning it, at most once, then
# probes the system and rolls back when a probe fails. Result: /var/lib/nixos-approved-deploy/last.json
# (runs/, history.jsonl). deploy-homelab (legion, sudo touch) stays as the other way in.
#
# Trust model (lux, i.e. every agent, and the gateway's user are untrusted):
#  - the gate is `dispatcher-gateway-approved check [--consume]`, run as root: it checks the owner's
#    passkey signature against the root-owned pinned file. The polkit rule only lets lux start the unit;
#  - root never runs git on lux's repositories: lux's git (setpriv, empty environment) only writes a pack
#    to a pipe, and root's git parses that stream (`index-pack --strict`) into a fresh repository of its
#    own. Objects are content-addressed, so a lying source can only make the run fail;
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
# marker (unverified.json) and run record formats compatible.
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

  # What every probe script may use; they run with the unit's PATH and $SNAP (the state before the switch).
  probeLib = ''
    failed_units() { systemctl list-units --state=failed --plain --no-legend --no-pager | awk 'NF {print $1}' | sort -u; }
    default_route() { { ip -4 route show default; ip -6 route show default; } | grep -c . || true; }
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
    RUN_TIMEOUT = cfg.timeouts.runSec;
    CHECK_TIMEOUT = cfg.timeouts.checkSec;
    IMPORT_TIMEOUT = cfg.timeouts.importSec;
    EVAL_TIMEOUT = cfg.timeouts.evalSec;
    BUILD_TIMEOUT = cfg.timeouts.buildSec;
    SWITCH_TIMEOUT = cfg.timeouts.switchSec;
    PROBE_TIMEOUT = cfg.timeouts.probeSec;
    PROBE_CMD_TIMEOUT = cfg.timeouts.probeCommandSec;
    PROBE_INTERVAL = cfg.timeouts.probeIntervalSec;
    SETTLE = cfg.timeouts.settleSec;
    MAX_PACK_BYTES = cfg.maxPackBytes;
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
      findutils
      gawk
      git
      gnugrep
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
            $SNAP (failed-before, state-before, route-before: the state before the switch) and the functions
            failed_units, new_failed_units and default_route.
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
        Template started as <template>nixos-approved-deploy@<sha>.service after a rollback (its message
        says the unit failed). "" disables it. A deployed or refused run only writes the journal.
      '';
    };
    maxPackBytes = lib.mkOption {
      type = lib.types.ints.positive;
      default = 2147483648;
      description = "Largest pack root accepts from the source user.";
    };
    keepRuns = lib.mkOption {
      type = lib.types.ints.positive;
      default = 200;
      description = "Run records kept in runs/.";
    };
    timeouts = {
      runSec = seconds 3600 "The whole run (TimeoutStartSec). The build is cut so that switch, probes and rollback still fit.";
      checkSec = seconds 60 "The approval verifier.";
      importSec = seconds 300 "Reading one commit from a bare repository.";
      evalSec = seconds 1200 "Evaluation (a fresh cache: it fetches the public inputs every run).";
      buildSec = seconds 1800 "Realising the system.";
      switchSec = seconds 1200 "switch-to-configuration, forward and back.";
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
        assertion = cfg.timeouts.runSec > cfg.timeouts.switchSec + cfg.timeouts.settleSec + cfg.timeouts.probeSec + 60;
        message = "approvedDeploy.timeouts.runSec leaves no time for a build before the switch.";
      }
    ];

    # Neither may be a trusted nix user (modules/agent-nix-trust.nix; defining the list replaces its default).
    agentNixTrust.users = [cfg.user cfg.evalUser];

    approvedDeploy.probes = {
      sshd.script = unitActive "sshd.service";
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
        [ "$(cat "$SNAP/route-before")" != 0 ] || { echo "no default route before the switch"; exit 0; }
        [ "$(default_route)" != 0 ] || { echo "the default route is gone"; exit 1; }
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
        TimeoutStopSec = cfg.timeouts.switchSec + cfg.timeouts.settleSec + cfg.timeouts.probeSec + 300;
        UMask = "0022";
        Nice = 10;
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
