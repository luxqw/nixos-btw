# Agent housekeeping for the laptop (home-manager user units):
#  - agent-cleanup: weekly disk cleanup (owner policy NX-1, no questions asked)
#  - t3-db-snapshot: daily streamed dump of the T3 state DB to homelab
# Claude transcripts are not in the offsite restic paths (owner decision DP-7).
# Also imports agent-switch.nix: the agent-run, YubiKey-approved switch of legion.
{
  lib,
  pkgs,
  utils,
  ...
}: let
  home = "/home/lux";
  transcripts = "${home}/.claude/projects";
  transcriptsStore = "/nix/space/claude-projects";
  transcriptsMount = "${utils.escapeSystemdPath transcripts}.mount";

  cleanup = pkgs.writeShellApplication {
    name = "agent-cleanup";
    runtimeInputs = with pkgs; [coreutils findutils gawk gnugrep go nodejs procps nix uv util-linux systemd];
    text = ''
      mode=''${1:-normal}
      dry=''${CLEANUP_DRY_RUN:-0}
      state=''${AGENT_STATE_DIR:-${home}/.local/state}
      mkdir -p "$state"
      exec 9>"$state/agent-cleanup.lock"
      if ! flock -n 9; then
        echo "agent-cleanup: locked, another run is active"
        exit 0
      fi
      now=$(date +%s)
      n_codex=0 n_tr=0 n_tmp=0 freed=0

      exec 3>&1 # dry-run lines stay visible where a caller discards the command's own output
      run() { if [ "$dry" = 1 ]; then echo "dry-run: $*" >&3; else "$@"; fi; }
      # freed = the bytes this run removed, not a free-space delta: other writers move that at the same time.
      size_of() { { du -sB1 -- "$@" 2>/dev/null || true; } | awk '{ s += $1 } END { printf "%d", s }'; }
      del() { # PATH...: remove and count
        local b
        b=$(size_of "$@")
        run rm -rf -- "$@" || return 1
        freed=$((freed + b))
      }
      shrink() { # DIR COMMAND...: run a tool's own cache cleaner and count what left DIR
        local d=$1 a b rc=0
        shift
        a=$(size_of "$d")
        run "$@" || rc=$?
        b=$(size_of "$d")
        if [ "$a" -gt "$b" ]; then freed=$((freed + a - b)); fi
        return "$rc"
      }
      in_use() { # DIR: a process of ours runs in it, holds a file in it or has it in its environment
        [ -n "$(find /proc/[0-9]*/cwd /proc/[0-9]*/fd -maxdepth 1 \( -lname "$1" -o -lname "$1/*" \) -print -quit 2>/dev/null)" ] \
          || grep -qsF -- "$1" /proc/[0-9]*/environ
      }

      # 1. nix store GC. Never -d: system generations stay.
      avail_before=$(df -B1 --output=avail ${home} | tail -n 1 | tr -d ' ')
      if [ "$dry" = 1 ]; then
        nix-collect-garbage --dry-run 2>&1 | tail -n 1 || true
      else
        nix-collect-garbage 2>&1 | tail -n 1 || echo "nix-collect-garbage failed"
      fi

      # 2. leaked Codex temp dirs (read-only trees), older than 1 day
      while IFS= read -r d; do
        [ -n "$d" ] || continue
        run chmod -R u+w "$d"
        del "$d" || echo "$d: not removed"
        n_codex=$((n_codex + 1))
      done < <(find ${home}/.codex/.tmp/bundled-marketplaces -maxdepth 1 -name 'openai-bundled.staging-*' -mtime +1 2>/dev/null;
               find ${home}/.codex/.tmp -maxdepth 1 -name 'git-*' -mtime +1 2>/dev/null)

      # 2b. regenerable caches. Never touched: ~/.cache/whisper-cpp (speech models), ~/Downloads,
      # ~/Backups, Steam, Trash, the T3 DB; nothing outside $HOME except the nix GC above and agent folders in /tmp (2c).
      have() { command -v "$1" >/dev/null 2>&1; }
      proc_running() { pgrep -u "$(id -u)" -x -- "$1" >/dev/null 2>&1; }
      # a profile lock is a symlink whose target ends in the owner pid (zen: host:+PID, chromium: host-PID)
      lock_alive() {
        local l t pid
        for l in "$@"; do
          [ -L "$l" ] || continue
          t=$(readlink "$l") || continue
          pid=''${t##*[+-]}
          case $pid in "" | *[!0-9]*) continue ;; esac
          kill -0 "$pid" 2>/dev/null && return 0
        done
        return 1
      }
      zen_running() { proc_running zen-beta || proc_running zen || lock_alive ${home}/.config/zen/*/lock; }
      chromium_running() { proc_running chromium || pgrep -u "$(id -u)" -f chromium-unwrapped >/dev/null 2>&1 || lock_alive ${home}/.config/chromium/SingletonLock; }
      nix_busy() {
        proc_running nix || proc_running nixos-rebuild || proc_running nh \
          || systemctl is-active --quiet nixos-agent-switch.service 2>/dev/null \
          || systemctl --user is-active --quiet nixos-agent-switch.service 2>/dev/null
      }
      wipe_dir() { # empty a cache dir but keep the dir itself
        [ -d "$1" ] || return 0
        run chmod -R u+w "$1" 2>/dev/null || true
        shrink "$1" find "$1" -mindepth 1 -delete || echo "cache $1: not fully removed"
      }
      uv_clean() {
        [ -d ${home}/.cache/uv ] && have uv || return 0
        if proc_running uv; then echo "uv running: cache kept"; return 0; fi
        shrink ${home}/.cache/uv timeout 120 uv cache "$1" || echo "uv cache $1 failed or timed out"
      }

      [ -d ${home}/.cache/go-build ] && have go && { shrink ${home}/.cache/go-build go clean -cache || echo "go clean -cache failed"; }
      [ -d ${home}/.npm/_cacache ] && have npm && { shrink ${home}/.npm/_cacache npm cache clean --force 2>/dev/null || echo "npm cache clean failed"; }
      uv_clean prune
      # Nix caches go whole: an emptied directory makes Nix fail ("could not find repository").
      if nix_busy; then
        echo "nix busy: nix caches kept"
      else
        for d in ${home}/.cache/nix/tarball-cache-v2 ${home}/.cache/nix/gitv3; do
          if [ -d "$d" ]; then
            run chmod -R u+w "$d" 2>/dev/null || true
            del "$d" || echo "cache $d: not removed"
          fi
        done
      fi
      for d in ${home}/.cache/chromium-headless ${home}/.config/chromium-headless; do
        if [ -d "$d" ]; then
          shrink "$d" find "$d" -mindepth 1 -maxdepth 1 -name 'scoped_dir*' -mtime +1 -exec rm -rf -- {} + || true
        fi
      done
      if [ -d ${home}/.cache/ms-playwright-mcp ]; then
        shrink ${home}/.cache/ms-playwright-mcp find ${home}/.cache/ms-playwright-mcp -mindepth 1 -maxdepth 1 -mtime +1 -exec rm -rf -- {} + || true
      fi
      # old Zed external-agent versions: keep the newest per agent, and only drop dirs older than 1 day
      if proc_running zed || proc_running zeditor || proc_running zed-editor; then
        echo "zed running: external agents kept"
      else
        for agent in ${home}/.local/share/zed/external_agents/registry/*/; do
          case $agent in */icons/ | */npx/) continue ;; esac
          while IFS= read -r old; do
            [ -n "$old" ] || continue
            if [ -n "$(find "$old" -maxdepth 0 -mtime +1 2>/dev/null)" ]; then del "$old" || true; fi
          done < <(find "$agent" -mindepth 1 -maxdepth 1 -type d -name 'v_*' -printf '%T@ %p\n' 2>/dev/null | sort -rn | tail -n +2 | cut -d' ' -f2-)
        done
      fi
      if [ -d ${home}/.t3/userdata/logs ]; then
        shrink ${home}/.t3/userdata/logs find ${home}/.t3/userdata/logs -type f -mtime +14 -delete || true
      fi

      if [ "$mode" = low ]; then
        [ -d ${home}/go/pkg/mod ] && have go && { shrink ${home}/go/pkg/mod go clean -modcache || echo "go clean -modcache failed"; }
        uv_clean clean
        if zen_running; then echo "zen running: cache kept"; else wipe_dir ${home}/.cache/zen; fi
        if chromium_running; then echo "chromium running: cache kept"; else wipe_dir ${home}/.cache/chromium; fi
      fi

      # 2c. agent scratch in /tmp, which shares the partition with /home: session folders with nothing newer than
      # 3 days (owner decision, 2026-12-17) and nix-shell folders older than 1 day that no process uses.
      tmp=''${CLEANUP_TMP:-/tmp}
      while IFS= read -r d; do
        [ -n "$d" ] || continue
        [ -z "$(find "$d" -mtime -3 -print -quit 2>/dev/null)" ] || continue
        in_use "$d" && continue
        if del "$d"; then n_tmp=$((n_tmp + 1)); fi
      done < <(find "$tmp/claude-$(id -u)" -mindepth 2 -maxdepth 2 -type d -name '????????-????-????-????-????????????' 2>/dev/null)
      while IFS= read -r d; do
        [ -n "$d" ] || continue
        in_use "$d" && continue
        run chmod -R u+w "$d" 2>/dev/null || true
        if del "$d"; then n_tmp=$((n_tmp + 1)); fi
      done < <(find "$tmp" -mindepth 1 -maxdepth 1 -type d -user "$(id -u)" -name 'nix-shell.*' -mtime +1 2>/dev/null)

      # 3. transcripts: 30 days local, no offsite copy (owner decision DP-7)
      tr_days=30
      for dir in ${transcripts} ${home}/.codex/sessions ${home}/.codex/archived_sessions; do
        [ -d "$dir" ] || continue
        while IFS= read -r f; do
          del "$f" || continue
          n_tr=$((n_tr + 1))
          case $dir in
            */.claude/projects)
              s=''${f%.jsonl}
              if [ -d "$s" ] && [ -z "$(find "$s" -mtime -$((tr_days + 1)) -print -quit 2>/dev/null)" ]; then
                del "$s" || true
              fi ;;
          esac
        done < <(find "$dir" -type f \( -name '*.jsonl' -o -name '*.jsonl.zst' \) -mtime +"$tr_days" 2>/dev/null)
      done
      [ "$dry" = 1 ] || find ${home}/.codex/sessions -mindepth 1 -type d -empty -delete 2>/dev/null || true

      avail_after=$(df -B1 --output=avail ${home} | tail -n 1 | tr -d ' ')
      result="freed_mb=$((freed / 1048576))"
      [ "$freed" -gt 0 ] || result="freed_mb=0 skipped=nothing-eligible"

      # Top 3 growers since the previous run, from the hourly sampler's TSV.
      tsv=''${DISK_GROWTH_TSV:-$state/disk-growth.tsv}
      stamp=$state/agent-cleanup-last
      growers=none
      if [ -s "$tsv" ]; then
        prev=$(cat "$stamp" 2>/dev/null || echo $((now - 604800)))
        growers=$(awk -F'\t' -v prev="$prev" '
          NR == 1 { for (i = 3; i <= NF; i++) name[i] = $i; nf = NF; next }
          $1 >= prev && !have { for (i = 3; i <= NF; i++) base[i] = $i; have = 1 }
          { for (i = 3; i <= NF; i++) last[i] = $i }
          END { if (!have) exit; for (i = 3; i <= nf; i++) if (name[i] != "nix_free" && base[i] ~ /^[0-9]+$/ && last[i] ~ /^[0-9]+$/) print last[i] - base[i], name[i] }' "$tsv" \
          | sort -rn | head -n 3 | awk '{printf "%s%s %+.0f MB", (NR > 1 ? ", " : ""), $2, $1 / 1048576}') || growers=none
        [ -n "$growers" ] || growers=none
      fi
      if [ "$dry" != 1 ]; then
        mkdir -p ${home}/.local/state
        echo "$now" >"$stamp"
        # the low-mode limiter (disk-watch) reads this: when, free before, free after
        if [ "$mode" = low ]; then echo "$now $avail_before $avail_after" >"$state/agent-cleanup-low.state"; fi
      fi

      echo "agent-cleanup: mode=$mode dry=$dry $result codex_tmp=$n_codex tmp_dirs=$n_tmp transcripts_deleted=$n_tr top_growers: $growers"
    '';
  };

  # Cheap hourly sample of where the disk goes (feeds the cleanup log's top growers).
  # /nix is its own partition and du over the store is expensive: only its free space is sampled (nix_free).
  # /tmp shares the partition with /home (last column, tmp).
  sampler = pkgs.writeShellApplication {
    name = "disk-growth-sample";
    runtimeInputs = with pkgs; [coreutils gawk util-linux];
    text = ''
      tsv=''${DISK_GROWTH_TSV:-${home}/.local/state/disk-growth.tsv}
      now=$(date +%s)
      dirs=(.cache .cache/go-build .cache/codex-runtimes .cache/whisper-cpp .cache/zen .cache/chromium
        .cache/yt-music .cache/nix .config/zen .config/chromium-headless .npm go .t3/userdata .t3/worktrees
        .claude/projects .codex .local/share/zed Documents/projects)
      header=$(printf 'ts\tfree'; for d in "''${dirs[@]}"; do printf '\t%s' "$d"; done; printf '\tnix_free\ttmp')
      mkdir -p "$(dirname "$tsv")"
      if [ -s "$tsv" ] && [ "$(head -n 1 "$tsv")" != "$header" ]; then mv "$tsv" "$tsv.old"; fi
      [ -s "$tsv" ] || printf '%s\n' "$header" >"$tsv"
      row=$(printf '%s\t%s' "$now" "$(df -B1 --output=avail ${home} | tail -n 1 | tr -d ' ')")
      for d in "''${dirs[@]}"; do
        if [ -d "${home}/$d" ]; then
          sz=$(nice -n 19 ionice -c 3 du -sb "${home}/$d" 2>/dev/null | cut -f1 || true)
          row+=$(printf '\t%s' "''${sz:-NA}")
        else
          row+=$(printf '\tNA')
        fi
      done
      nix_free=$(df -B1 --output=avail /nix 2>/dev/null | tail -n 1 | tr -d ' ' || true)
      row+=$(printf '\t%s' "''${nix_free:-NA}")
      tmp_size=$(nice -n 19 ionice -c 3 du -sxb /tmp 2>/dev/null | cut -f1 || true)
      row+=$(printf '\t%s' "''${tmp_size:-NA}")
      printf '%s\n' "$row" >>"$tsv"
      # keep 30 days of rows
      awk -F'\t' -v cut=$((now - 2592000)) 'NR == 1 || $1 >= cut' "$tsv" >"$tsv.tmp" && mv "$tsv.tmp" "$tsv"
      echo "disk-growth-sample: $(wc -l <"$tsv") lines"
    '';
  };

  # Starts agent-cleanup in low mode when /home is below DISK_LOW_GB (default 15).
  # /nix is left alone: nix frees it itself (min-free, the daily nh clean) and legion-watch reports it when low.
  diskWatch = pkgs.writeShellApplication {
    name = "disk-watch";
    runtimeInputs = with pkgs; [coreutils gawk];
    text = ''
      state=''${AGENT_STATE_DIR:-${home}/.local/state}
      now=$(date +%s)

      min=''${DISK_LOW_GB:-15}
      avail=$(df -B1 --output=avail ${home} | tail -n 1 | tr -d ' ')
      case $avail in "" | *[!0-9]*) exit 0 ;; esac
      awk -v a="$avail" -v m="$min" 'BEGIN { exit !(a < m * 1073741824) }' || exit 0
      # Limiter: after a low run, run again only if free space fell by 1 GB since that run or a day
      # passed; if that run freed less than 500 MB, back off to once a day.
      if [ -r "$state/agent-cleanup-low.state" ] && read -r l_ts l_before l_after <"$state/agent-cleanup-low.state"; then
        age=$((now - l_ts))
        if [ "$age" -ge 86400 ]; then
          :
        elif [ $((l_after - l_before)) -lt 524288000 ]; then
          echo "disk-watch: low, but the last low run (''${age}s ago) freed < 500 MB: backing off to daily"
          exit 0
        elif [ "$avail" -gt $((l_after - 1073741824)) ]; then
          echo "disk-watch: low, but free space has not dropped 1 GB since the last low run (''${age}s ago)"
          exit 0
        fi
      fi
      echo "disk-watch: $((avail / 1073741824)) GB free (< $min GB), starting low-mode cleanup"
      # shellcheck disable=SC2086
      ''${DISK_WATCH_CMD:-systemctl --user start --no-block agent-cleanup-low.service}
    '';
  };

  # Runs right before every mount of the transcripts. The first time it moves them while agents may be writing: copy, swap
  # in an empty folder, copy what changed meanwhile. The old copy stays as projects.pre-move until it is compared.
  # Every time it adds the lines that landed in the uncovered folder (during the move or after a rollback).
  transcriptsMove = pkgs.writeShellApplication {
    name = "claude-projects-move";
    runtimeInputs = with pkgs; [coreutils findutils rsync util-linux];
    text = ''
      src=''${MOVE_SRC:-${transcripts}}
      dst=''${MOVE_DST:-${transcriptsStore}}
      old=$src.pre-move
      done_mark=$dst.moved
      if mountpoint -q "$src"; then exit 0; fi
      mkdir -p "$src" "$dst"
      chmod 700 "$dst"
      if [ ! -e "$done_mark" ]; then
        # Cut off between the two renames below: the folder tree never holds files, so a file means it is the original.
        if [ ! -e "$old" ] && [ -n "$(find "$src.new" -type f -print -quit 2>/dev/null)" ]; then
          mv -T "$src.new" "$old"
        fi
        if [ ! -e "$old" ]; then
          # 24 = a file vanished while copying
          rsync -a "$src/" "$dst/" || [ $? = 24 ]
          rsync -a "$src/" "$dst/" || [ $? = 24 ]
          # Same folders, no files, swapped in one step: a writer never meets a missing folder.
          rm -rf -- "$src.new"
          mkdir "$src.new"
          rsync -a -f '+ */' -f '- *' "$src/" "$src.new/"
          mv --exchange -T "$src.new" "$src"
          mv -T "$src.new" "$old"
        fi
        rsync -a "$old/" "$dst/"
        touch "$done_mark"
      fi
      while IFS= read -r -d "" f; do
        mkdir -p "$dst/$(dirname "$f")"
        cat "$src/$f" >>"$dst/$f"
        rm -f -- "$src/$f"
      done < <(find "$src" -type f -printf '%P\0')
    '';
  };

  snapshot = pkgs.writeShellApplication {
    name = "t3-db-snapshot";
    runtimeInputs = with pkgs; [coreutils openssh sqlite zstd];
    text = builtins.readFile ./t3-db-snapshot.sh;
  };
in {
  imports = [./agent-switch.nix];

  # Claude transcripts are mostly screenshots and filled /home (5 to 23 GB in 10 days, December 2026); /nix has the room.
  # A bind mount, not a link: find and du do not follow a link, and agents compare resolved paths.
  fileSystems.${transcripts} = {
    device = transcriptsStore;
    fsType = "none";
    options = ["bind" "nofail"];
  };
  systemd.services.claude-projects-move = {
    description = "Put the Claude transcripts on the /nix partition";
    before = [transcriptsMount];
    requiredBy = [transcriptsMount];
    unitConfig.RequiresMountsFor = [home "/nix/space"];
    serviceConfig = {
      Type = "oneshot";
      User = "lux";
      ExecStart = lib.getExe transcriptsMove;
      TimeoutStartSec = "30min";
    };
  };

  home-manager.users.lux = {
    systemd.user.services = {
      agent-cleanup = {
        Unit.Description = "Weekly agent cleanup (nix GC, temp dirs, caches, transcripts)";
        Service = {
          Type = "oneshot";
          ExecStart = lib.getExe cleanup;
          TimeoutStartSec = "2h";
          Nice = 10;
          IOSchedulingClass = "idle";
        };
      };
      agent-cleanup-low = {
        Unit.Description = "Agent cleanup, low-disk mode (adds modcache, browser caches)";
        Service = {
          Type = "oneshot";
          ExecStart = "${lib.getExe cleanup} low";
          TimeoutStartSec = "2h";
          Nice = 10;
          IOSchedulingClass = "idle";
        };
      };
      disk-watch = {
        Unit.Description = "Start low-mode cleanup when /home is nearly full";
        Service = {
          Type = "oneshot";
          ExecStart = lib.getExe diskWatch;
        };
      };
      disk-growth-sample = {
        Unit.Description = "Sample directory sizes for growth tracking";
        Service = {
          Type = "oneshot";
          ExecStart = lib.getExe sampler;
          Nice = 19;
          IOSchedulingClass = "idle";
        };
      };
      t3-db-snapshot = {
        Unit.Description = "Stream a T3 state DB snapshot to homelab";
        Service = {
          Type = "oneshot";
          ExecStart = lib.getExe snapshot;
          TimeoutStartSec = "2h";
          Nice = 10;
          IOSchedulingClass = "idle";
        };
      };
    };
    systemd.user.timers = {
      agent-cleanup = {
        Unit.Description = "Weekly agent cleanup";
        Timer = {
          OnCalendar = "weekly";
          Persistent = true;
          RandomizedDelaySec = "1h";
        };
        Install.WantedBy = ["timers.target"];
      };
      disk-watch = {
        Unit.Description = "Check free space every 30 minutes";
        Timer = {
          OnBootSec = "10min";
          OnUnitActiveSec = "30min";
        };
        Install.WantedBy = ["timers.target"];
      };
      disk-growth-sample = {
        Unit.Description = "Hourly directory size sample";
        Timer = {
          OnBootSec = "5min";
          OnUnitActiveSec = "1h";
        };
        Install.WantedBy = ["timers.target"];
      };
      t3-db-snapshot = {
        Unit.Description = "Daily T3 DB snapshot to homelab";
        Timer = {
          OnCalendar = "daily";
          Persistent = true;
          RandomizedDelaySec = "1h";
        };
        Install.WantedBy = ["timers.target"];
      };
    };
  };
}
