{
  config,
  lib,
  pkgs,
  inputs,
  ...
}: let
  t3Pkgs = inputs.t3-code-nix.packages.${pkgs.stdenv.hostPlatform.system};
  t3Release = import ./t3code-nightly.nix;
  # The deployed dispatcher CLI (the study timers below call it by its store path). It must be the `dispatcher-browser`
  # package, the one services.dispatcher-bridge uses (configuration.nix): only its `work` wrapper sets
  # DISPATCHER_PLAYWRIGHT_MCP / DISPATCHER_PLAYWRIGHT_BROWSERS, which the agent browser (`work browser mcp`, started by
  # `work study collect`) needs. The `default` package has no Playwright. The assert fails the evaluation if the attribute
  # ever points at another package.
  dispatcherBrowser = inputs.dispatcher.packages.${pkgs.stdenv.hostPlatform.system}.dispatcher-browser;
  dispatcherWork = assert lib.hasPrefix "dispatcher-browser-" dispatcherBrowser.name; lib.getExe' dispatcherBrowser "work";
  # Discord 1.0.171 dropped the old moduleUpdater that nixpkgs still relies on
  # (modules symlinked into ~/.config/discord/<ver>/modules), so it crashes
  # with "Cannot find module 'discord_desktop_core'". Point it at the store
  # modules through build_info.json instead. Drop once nixpkgs fixes it.
  discordFixed = pkgs.discord.override {
    unwrappedDiscord = pkgs.discord.passthru.unwrappedDiscord.overrideAttrs (old: {
      postInstall =
        (old.postInstall or "")
        + ''
          bi=$out/opt/Discord/resources/build_info.json
          ${lib.getExe pkgs.jq} --arg root "$out/opt/Discord/modules" \
            '. + {localModulesRoot: $root, disableUpdater: true}' "$bi" > "$bi.new"
          mv "$bi.new" "$bi"
        '';
    });
  };
  # Newer server builds bundle a Vulkan transcriber and musl twins of glibc
  # modules; the musl ones never load on NixOS.
  t3Server = (t3Pkgs.t3code-server-nightly.override {release = t3Release;}).overrideAttrs (old: {
    buildInputs = old.buildInputs ++ [pkgs.vulkan-loader];
    autoPatchelfIgnoreMissingDeps = ["libc.musl-x86_64.so.1"];
  });
  nvimGrammars = pkgs.symlinkJoin {
    name = "nvim-treesitter-parsers";
    paths = with pkgs.vimPlugins.nvim-treesitter.grammarPlugins; [
      bash
      c
      diff
      go
      gomod
      gosum
      gowork
      html
      javascript
      json
      lua
      luadoc
      luap
      markdown
      markdown_inline
      nix
      printf
      python
      query
      regex
      toml
      vim
      vimdoc
      xml
      yaml
    ];
  };

  goimports = pkgs.runCommandLocal "goimports-${pkgs.gotools.version}" {} ''
    install -Dm755 ${pkgs.gotools}/bin/.goimports-wrapped $out/bin/goimports
  '';

  zellij-pick = pkgs.writeShellApplication {
    name = "zellij-pick";
    runtimeInputs = with pkgs; [zellij fzf zoxide findutils coreutils gawk];
    text = ''
      out=$(
        {
          zellij ls -s 2>/dev/null | sed 's/^/@/'
          find "$HOME/Documents/projects" -mindepth 1 -maxdepth 1 -type d | sort
          zoxide query -l
        } | awk '!seen[$0]++' \
          | fzf --reverse --print-query --prompt "session> " \
              --header "@ = session · dir = project session · type a new name + Enter"
      ) || [ -n "$out" ] || exit 0

      query=$(sed -n 1p <<<"$out")
      pick=$(sed -n 2p <<<"$out")
      pick=''${pick:-$query}
      [ -n "$pick" ] || exit 0

      if [[ $pick == @* ]]; then
        name=''${pick#@}
        dir=$HOME
      elif [ -d "$pick" ]; then
        name=$(basename "$pick" | tr .: __)
        dir=$pick
      else
        name=$pick
        dir=$HOME
      fi

      if [ -n "''${ZELLIJ-}" ]; then
        zellij ls -s 2>/dev/null | grep -qxF "$name" || (cd "$dir" && zellij attach -b "$name")
        zellij action switch-session "$name"
      else
        cd "$dir" && exec zellij attach -c "$name"
      fi
    '';
  };

  zellij-scratch = pkgs.writeShellApplication {
    name = "zellij-scratch";
    runtimeInputs = with pkgs; [zellij gnugrep gawk coreutils findutils];
    text = ''
      # Keep the 3 last closed windows to resurrect; the rest free their numbers.
      # zellij drops session-metadata.kdl on close, so dir mtime is the close time.
      info=''${XDG_CACHE_HOME:-$HOME/.cache}/zellij/contract_version_1/session_info
      zellij ls -n 2>/dev/null \
        | awk '/EXITED/ && $1 ~ /^s-[0-9]+$/ {print $1}' \
        | (cd "$info" && xargs -r ls -dt -- 2>/dev/null) \
        | tail -n +4 \
        | while read -r s; do zellij delete-session "$s" >/dev/null 2>&1; done || true

      n=1
      while zellij ls -s 2>/dev/null | grep -qxF "s-$n"; do n=$((n + 1)); done
      exec zellij attach -c "s-$n"
    '';
  };

  # A switch failure does not identify the failed stage; leave recovery manual.
  mkDeploy = name: elevation:
    pkgs.writeShellApplication {
      inherit name;
      runtimeInputs = [pkgs.nh];
      text = ''
        flags=(-H homelab --target-host homelab --build-host homelab${elevation})
        status=0
        nh os switch "''${flags[@]}" "$@" || status=$?
        if [ "$status" -eq 0 ]; then
          exit 0
        fi
        echo "warning: switch failed (exit $status); no boot recovery was attempted" >&2
        echo "Only after inspecting an actual activation failure, register the generation manually with:" >&2
        printf ' %q' nh os boot "''${flags[@]}" "$@" >&2
        printf '\n' >&2
        exit "$status"
      '';
    };

  deploy-homelab = mkDeploy "deploy-homelab" " -e passwordless";
  deploy-homelab-pw = mkDeploy "deploy-homelab-pw" "";

  torrent-add = pkgs.writeShellApplication {
    name = "torrent-add";
    runtimeInputs = with pkgs; [openssh libnotify];
    text = ''
      send() {
        case $1 in
          magnet:*) printf '%s' "$1" | ssh homelab 'curl -sf --data-urlencode urls@- http://127.0.0.1:8080/api/v2/torrents/add' ;;
          *) ssh homelab 'curl -sf -F "torrents=@-;filename=upload.torrent" http://127.0.0.1:8080/api/v2/torrents/add' <"$1" ;;
        esac >/dev/null
      }

      for arg in "$@"; do
        if send "$arg"; then
          notify-send -a torrent "Sent to homelab" "''${arg:0:80}"
        else
          notify-send -a torrent -u critical "homelab rejected the torrent" "''${arg:0:80}"
        fi
      done
    '';
  };

  keyhints = pkgs.writeShellApplication {
    name = "keyhints";
    runtimeInputs = with pkgs; [python3 fzf];
    text = ''
      python3 "''${XDG_CONFIG_HOME:-$HOME/.config}/keyhints/keyhints.py" \
        | fzf --ansi --reverse --no-sort --nth=2.. --prompt "keys> " \
            --header "★ first · type an app (nvim, yazi, zellij, skills…) to filter · Esc closes"
    '';
  };

  # Legion-side homelab watchdog (homelab-watch.sh holds the logic; homelab-watch-test.sh tests it without a build).
  homelab-watch = pkgs.writeShellApplication {
    name = "homelab-watch";
    runtimeInputs = with pkgs; [curl coreutils findutils libnotify];
    text = builtins.readFile ./homelab-watch.sh;
  };

  # Desk-break nudge (life-break.py holds the logic; life-break-test.py tests it without a build). swayidle runs its
  # idle and resume commands through `sh`, hence bash.
  life-break = pkgs.writeShellApplication {
    name = "life-break";
    runtimeInputs = with pkgs; [python3 swayidle libnotify bash];
    text = ''
      exec python3 ${./life-break.py} "$@"
    '';
  };

  # Work records <-> Super Productivity <-> T3 threads (sp-sync.mjs holds the logic).
  sp-sync = pkgs.writeShellApplication {
    name = "sp-sync";
    runtimeInputs = with pkgs; [nodejs_22 util-linux];
    text = ''
      # ~/.t3/bin/t3 runs the AppImage's generic-Linux binary, which only starts inside T3's
      # FHS bwrap (a systemd unit gets stub-ld, exit 127); the server package's t3 is patched for NixOS.
      export SP_SYNC_T3="''${SP_SYNC_T3:-${t3Server}/bin/t3}"
      # The registry is read through the deployed dispatcher CLI (the same `work` as the profile's), not whatever is on PATH.
      export SP_SYNC_WORK="''${SP_SYNC_WORK:-${dispatcherWork}}"
      # TK-5: tags are created once by `work sp` (task/idea/note); sp-sync never creates tags.
      export SP_SYNC_CREATE_TAGS="''${SP_SYNC_CREATE_TAGS:-0}"
      # Real runs hold an exclusive lock (a second one exits 0 at once); a dry run only reads.
      for arg in "$@"; do
        if [ "$arg" = "--dry-run" ]; then exec node ${./sp-sync.mjs} "$@"; fi
      done
      state="''${XDG_STATE_HOME:-$HOME/.local/state}/sp-sync"
      mkdir -p "$state"
      rc=0
      flock -n -E 99 "$state/lock" node ${./sp-sync.mjs} "$@" || rc=$?
      if [ "$rc" -eq 99 ]; then
        echo "sp-sync: another run is active; nothing to do"
        exit 0
      fi
      exit "$rc"
    '';
  };

  mkObsidianPlugin = pluginId: {
    repo,
    version,
    hashes,
  }:
    pkgs.runCommandLocal "obsidian-plugin-${pluginId}-${version}" {} (''
        mkdir -p "$out"
      ''
      + lib.concatStrings (lib.mapAttrsToList (file: hash: ''
          cp ${pkgs.fetchurl {
            url = "https://github.com/${repo}/releases/download/${version}/${file}";
            inherit hash;
          }} "$out/${file}"
        '')
        hashes));

  obsidianPlugins = lib.mapAttrs mkObsidianPlugin {
    obsidian-livesync = {
      repo = "vrtmrz/obsidian-livesync";
      version = "1.0.28";
      hashes = {
        "main.js" = "sha256-zR6F8WZLB1/WHRdWWNUEOQ+Nnx+VyebHyN8byw0V+m4=";
        "manifest.json" = "sha256-oSEnQ8RXtiXlhJEsuYS1nnVuqZTjllKhQup4Wc/lUIY=";
        "styles.css" = "sha256-S6AL70F+6Y2aYt2f67eS3GVVlJz8no4GlFCtaZqyufA=";
      };
    };
  };

  obsidian-plugins = pkgs.writeShellApplication {
    name = "obsidian-plugins";

    runtimeInputs = with pkgs; [coreutils jq];

    text = ''
      vault="''${1:-$PWD}"

      if [ ! -d "$vault" ]; then
        echo "obsidian-plugins: no such vault: $vault" >&2
        exit 1
      fi

      plugins_file="$vault/.obsidian/community-plugins.json"

      install_plugin() {
        dir="$vault/.obsidian/plugins/$1"

        mkdir -p "$dir"
        cp --no-preserve=mode,ownership "$2"/* "$dir/"

        if [ -f "$plugins_file" ]; then
          jq --arg id "$1" 'if index($id) then . else . + [$id] end' \
            "$plugins_file" > "$plugins_file.tmp"
          mv "$plugins_file.tmp" "$plugins_file"
        else
          jq -n --arg id "$1" '[$id]' > "$plugins_file"
        fi

        echo "obsidian-plugins: $1 -> $dir"
      }

      mkdir -p "$vault/.obsidian/plugins"

      ${lib.concatStringsSep "\n" (lib.mapAttrsToList
        (pluginId: drv: ''install_plugin "${pluginId}" "${drv}"'')
        obsidianPlugins)}
    '';
  };

  # DMS writes the colours (dank-colors.css, matugen.conf) next to these.
  gtkCss = dir: ''
    @import url("file://${config.xdg.configHome}/${dir}/dank-colors.css");
  '';

  qtctConf = version: ''
    [Appearance]
    color_scheme_path=${config.xdg.configHome}/qt${version}ct/colors/matugen.conf
    custom_palette=true
    icon_theme=Papirus-Dark
    style=Fusion
  '';
in {
  imports = [inputs.t3-code-nix.homeModules.t3code];

  home.username = "lux";
  home.homeDirectory = "/home/lux";

  home.stateVersion = "25.11";

  home.sessionPath = ["${config.home.homeDirectory}/.local/bin"];

  home.sessionVariables = {
    EDITOR = "nvim";
    VISUAL = "nvim";
  };

  programs.home-manager.enable = true;

  services.udiskie = {
    enable = true;
    automount = true;
    tray = "never";
  };

  programs.zsh = {
    enable = true;
    enableCompletion = true;
    syntaxHighlighting.enable = true;
    autocd = true;

    autosuggestion = {
      enable = true;
      strategy = ["history" "completion"];
    };

    plugins = [
      {
        name = "zsh-completions";
        src = pkgs.zsh-completions;
      }
    ];

    history = {
      size = 10000;
      save = 10000;
      ignoreDups = true;
      ignoreSpace = true;
      share = true;
      extended = true;
    };

    completionInit = ''
      autoload -Uz compinit
      zcompdump="''${XDG_CACHE_HOME:-$HOME/.cache}/zsh/zcompdump"
      mkdir -p "''${zcompdump:h}"
      if [[ -f "$zcompdump" && -n "$zcompdump"(#qN.mh+24) ]]; then
        compinit -C -d "$zcompdump"
      else
        compinit -d "$zcompdump"
      fi
      zstyle ':completion:*' menu select
      zstyle ':completion:*' matcher-list 'm:{a-zA-Z}={A-Za-z}' 'r:|[._-]=* r:|=*'
      zstyle ':completion:*' list-colors "''${(s.:.)LS_COLORS}"
      zstyle ':completion:*' group-name '""'
      zstyle ':completion:*:descriptions' format '%F{cyan}-- %d --%f'
      zstyle ':completion:*:warnings' format '%F{red}-- no matches found --%f'
    '';

    shellAliases = {
      ls = "eza";
      cat = "bat";
      edit = "nvim /etc/nixos/";
      rebuild = "nh os switch";
      rebuild-test = "nh os test";
      update = "nh os build --update --diff always";
      nx = "cd /etc/nixos";
    };

    initContent = lib.mkOrder 950 ''
      setopt no_case_glob
      setopt complete_in_word
      setopt auto_pushd
      setopt pushd_ignore_dups
      unsetopt beep

      stty -ixon

      bindkey '^[[1;5D' backward-word
      bindkey '^[[1;5C' forward-word
    '';
  };

  programs.starship = {
    enable = true;
    enableZshIntegration = true;

    settings = {
      add_newline = true;

      format = "$username$hostname$directory$nix_shell$cmd_duration$line_break$character";

      username = {
        style_user = "bold green";
        show_always = false;
        format = "[$user]($style)";
      };

      hostname = {
        ssh_only = true;
        style = "bold green";
        format = "[@$hostname]($style) ";
      };

      directory = {
        style = "bold cyan";
        truncation_length = 0;
        truncate_to_repo = false;
      };

      character = {
        success_symbol = "[❯](bold green)";
        error_symbol = "[❯](bold red)";
      };

      nix_shell = {
        symbol = " ";
        format = "via [$symbol$state]($style) ";
      };

      cmd_duration = {
        min_time = 2000;
        format = "took [$duration](bold yellow) ";
      };
    };
  };

  programs.atuin = {
    enable = true;
    enableZshIntegration = true;

    settings = {
      auto_sync = false;
      update_check = false;
      style = "compact";
    };
  };

  programs.fzf = {
    enable = true;
    enableZshIntegration = true;
    historyWidget.command = "";
  };

  programs.zoxide.enable = true;

  programs.direnv = {
    enable = true;
    nix-direnv.enable = true;
  };

  programs.t3code = {
    enable = true;
    # The AppImage runs in bwrap with only a fixed list of /etc mounted, so
    # projects under /etc/nixos need their own bind.
    package = t3Pkgs.t3code-nightly.override {
      release = t3Release;
      appimageTools =
        pkgs.appimageTools
        // {
          wrapType2 = args:
            pkgs.appimageTools.wrapType2 (args // {extraBwrapArgs = ["--bind /etc/nixos /etc/nixos"];});
        };
    };
  };

  # The package copies only usr/share out of the AppImage, and its .desktop
  # sits at the root, so the launcher never sees T3 Code without this.
  xdg.desktopEntries.t3code = {
    name = "T3 Code";
    exec = "t3code %U";
    icon = "t3code";
    comment = "Desktop app for coding agents";
    categories = ["Development"];
    mimeType = ["x-scheme-handler/t3code"];
    settings.StartupWMClass = "com.t3tools.T3Code";
  };

  xdg.configFile."keyhints" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/keyhints";
    force = true;
  };

  xdg.configFile."zellij/config.kdl" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/zellij/config.kdl";
    force = true;
  };

  # DMS renders this template on every colour change; zellij reads the result
  # as theme "dms" (dotfiles/zellij/config.kdl). matugen wants absolute paths.
  # A plugin-style config under matugen/dms/configs/ leaves a user's own
  # matugen/config.toml free.
  xdg.configFile."matugen/dms/configs/zellij.toml".text = ''
    [templates.zellij]
    input_path = '/etc/nixos/dotfiles/zellij/dms-ui.kdl'
    output_path = '${config.xdg.configHome}/zellij/themes/dms.kdl'
  '';

  # The niri session. DMS writes its dms/*.kdl includes in this directory
  # (gitignored there).
  xdg.configFile."niri" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/niri";
    force = true;
  };

  # One rules file for Claude and Codex; the ~/.agents repo is its source.
  home.file = lib.genAttrs [".claude/CLAUDE.md" ".codex/AGENTS.md"] (_: {
    source = config.lib.file.mkOutOfStoreSymlink "${config.home.homeDirectory}/.agents/CLAUDE.md";
    force = true;
  });

  programs.foot = {
    enable = true;
    settings = {
      main = {
        font = "Iosevka NF:size=15";
        pad = "4x4";
        shell = lib.getExe zellij-scratch;
        # DMS's colours, written on each colour change; the include wins over
        # the static palette below, and the seed (below) keeps it resolvable.
        include = "${config.xdg.configHome}/foot/dank-colors.ini";
      };
      colors-dark = {
        foreground = "c0caf5";
        background = "1a1b26";
        alpha = "0.98";
        regular0 = "15161E";
        regular1 = "f7768e";
        regular2 = "9ece6a";
        regular3 = "e0af68";
        regular4 = "7aa2f7";
        regular5 = "bb9af7";
        regular6 = "7dcfff";
        regular7 = "a9b1d6";
        bright0 = "414868";
        bright1 = "f7768e";
        bright2 = "9ece6a";
        bright3 = "e0af68";
        bright4 = "7aa2f7";
        bright5 = "bb9af7";
        bright6 = "7dcfff";
        bright7 = "c0caf5";
        dim0 = "ff9e64";
        dim1 = "db4b4b";
      };
    };
  };
  xdg.configFile."foot/foot.ini".force = true;

  # foot refuses to start when an include is missing, so before DMS has written
  # its colours (a fresh home, or before the first wallpaper) seed the file.
  home.activation.seedFootTheme = lib.hm.dag.entryAfter ["writeBoundary"] ''
        theme_file="${config.xdg.configHome}/foot/dank-colors.ini"
        if [ ! -e "$theme_file" ]; then
          mkdir -p "$(dirname "$theme_file")"
          cat > "$theme_file" <<'THEME'
    [colors-dark]
    foreground=c0caf5
    background=1a1b26
    regular0=15161E
    regular1=f7768e
    regular2=9ece6a
    regular3=e0af68
    regular4=7aa2f7
    regular5=bb9af7
    regular6=7dcfff
    regular7=a9b1d6
    bright0=414868
    bright1=f7768e
    bright2=9ece6a
    bright3=e0af68
    bright4=7aa2f7
    bright5=bb9af7
    bright6=7dcfff
    bright7=c0caf5
    THEME
        fi
  '';

  programs.obs-studio = {
    enable = true;
    plugins = with pkgs.obs-studio-plugins; [
      obs-backgroundremoval
    ];
  };

  programs.zathura = {
    enable = true;
    options = {
      selection-clipboard = "clipboard";
    };
  };

  xdg.configFile."voxtype/config.toml".source = (pkgs.formats.toml {}).generate "voxtype.toml" {
    state_file = "auto";
    hotkey = {
      enabled = true;
      key = "RIGHTCTRL";
      mode = "push_to_talk";
    };
    audio = {
      device = "default";
      max_duration_secs = 120;
      pause_media = true;
    };
    whisper = {
      model = "${pkgs.fetchurl {
        url = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo.bin";
        hash = "sha256-H8cPd0046xaZk6w5Huo1fvR8iHV+9y7llDh5t+jivGk=";
      }}";
      language = ["ru" "en"];
      translate = false;
      # Whisper copies the prompt's style; without it, it sometimes writes
      # lowercase with no punctuation. A Russian-only prompt turns English into Russian.
      initial_prompt = "Привет! Короче, посмотри конфиг NixOS и логи. Please check the repository, then tell me what happened.";
      gpu_isolation = true;
    };
    output = {
      # wtype drops Cyrillic keystrokes in Electron; paste is lossless.
      # ctrl+shift+v pastes in foot and as plain text in Chromium.
      mode = "paste";
      paste_keys = "ctrl+shift+v";
      restore_clipboard = true;
      fallback_to_clipboard = true;
      append_text = " ";
      # Every notification may play a sound; the paste is the feedback.
      notification.on_transcription = false;
    };
  };

  systemd.user.services.voxtype = {
    Unit = {
      Description = "Voxtype push-to-talk dictation";
      PartOf = ["graphical-session.target"];
      After = ["graphical-session.target" "pipewire.service"];
      X-Restart-Triggers = ["${config.xdg.configFile."voxtype/config.toml".source}"];
    };
    Service = {
      ExecStart = "${lib.getExe pkgs.voxtype-vulkan} -q daemon";
      # The recording indicator: the nixpkgs package has voxtype-osd-quickshell
      # but not the QML it loads (quickshell/ in the source); qs is DMS's.
      Environment = ["VOXTYPE_OSD_QML_PATH=${pkgs.voxtype-vulkan.src}/quickshell"];
      Restart = "on-failure";
      RestartSec = 5;
    };
    Install.WantedBy = ["graphical-session.target"];
  };

  # One notification after 55 minutes of continuous activity (ext-idle-notify, which niri serves): 1 idle minute stops
  # the count, 5 start it over. `life-break pause` silences it until 04:00, at least 4 hours. Nothing about activity is
  # logged. Rollback: systemctl --user stop life-break (until the next login), or revert and switch.
  systemd.user.services.life-break = {
    Unit = {
      Description = "Desk-break nudge";
      PartOf = ["graphical-session.target"];
      After = ["graphical-session.target"];
      # A swayidle that keeps failing ends as `failed` instead of restarting forever.
      StartLimitIntervalSec = 300;
      StartLimitBurst = 5;
    };
    Service = {
      ExecStart = "${lib.getExe life-break} run";
      Restart = "on-failure";
      RestartSec = 5;
      # SIGTERM to the script only; it stops its swayidle itself, so a stop is not reported as a failure.
      KillMode = "mixed";
    };
    Install.WantedBy = ["graphical-session.target"];
  };

  # Telegram pass (dispatcher T3.2b): at 03:30 `work telegram digest-pass` reads the chats with new messages through the
  # local gateway endpoint (the tunnel; read-only tools, token in ~/.config/dispatcher/legion-agents.token), has a
  # tool-less headless model summarise each one into ~/Notes/People/<title>.md and proposes the promises it finds (shown in
  # the 10:00 digest with buttons). It waits up to 5 minutes for the tunnel (the Persistent catch-up may fire right after
  # wake) and exits 0 when nothing is new or the gateway stays down (the next night retries). A chat that fails is skipped
  # and parked after 3 nights (`work telegram status`); exit 1 only when the pass itself cannot go on (the model CLI logged
  # out or out of quota). The chat text goes to the model provider (owner decision M1b). Rollback:
  # systemctl --user disable --now telegram-digest-pass.timer
  systemd.user.services.telegram-digest-pass = {
    Unit.Description = "Nightly Telegram pass: People notes and promise proposals";
    Service = {
      Type = "oneshot";
      ExecStart = "${lib.getExe' inputs.dispatcher.packages.${pkgs.stdenv.hostPlatform.system}.default "work"} telegram digest-pass";
      # the pass starts `claude -p` (system profile)
      Environment = ["PATH=/run/wrappers/bin:/run/current-system/sw/bin"];
      TimeoutStartSec = "2h";
      Nice = 10;
    };
  };
  systemd.user.timers.telegram-digest-pass = {
    Unit.Description = "Run the Telegram pass every night";
    Timer = {
      OnCalendar = "*-*-* 03:30:00";
      Persistent = true;
    };
    Install.WantedBy = ["timers.target"];
  };

  # Watchdog for homelab (setup-review-v3 ticket 16a): every alert path to the phone runs on homelab, so legion checks
  # the public gateway URL every 10 minutes and, after 3 failures in a row while legion itself has network, shows one
  # desktop notification (and one on recovery). Logic and overrides: homelab-watch.sh. State: ~/.local/state/homelab-watch.
  # Rollback: systemctl --user disable --now homelab-watch.timer
  systemd.user.services.homelab-watch = {
    Unit.Description = "Check from legion that homelab answers";
    Service = {
      Type = "oneshot";
      ExecStart = lib.getExe homelab-watch;
    };
  };
  systemd.user.timers.homelab-watch = {
    Unit.Description = "Check homelab every 10 minutes";
    Timer = {
      OnBootSec = "5min";
      OnUnitActiveSec = "10min";
    };
    Install.WantedBy = ["timers.target"];
  };

  systemd.user.services.sp-file-captures = {
    Unit.Description = "File dispatcher voice captures into Super Productivity";
    Service = {
      Type = "oneshot";
      ExecStart = "${lib.getExe' inputs.dispatcher.packages.${pkgs.stdenv.hostPlatform.system}.default "work"} sp file-captures";
    };
  };
  systemd.user.timers.sp-file-captures = {
    Unit.Description = "File voice captures into Super Productivity every 5 minutes";
    Timer = {
      OnBootSec = "2min";
      OnUnitActiveSec = "5min";
    };
    Install.WantedBy = ["timers.target"];
  };

  systemd.user.services.sp-sync = {
    Unit.Description = "Sync work records with Super Productivity and T3 threads";
    Service = {
      Type = "oneshot";
      ExecStart = lib.getExe sp-sync;
    };
  };
  systemd.user.timers.sp-sync = {
    Unit.Description = "Run sp-sync every 5 minutes";
    Timer = {
      OnBootSec = "2min";
      OnUnitActiveSec = "5min";
    };
    Install.WantedBy = ["timers.target"];
  };

  # Daily local snapshot of the vpn root agent materials into vpn-root-history.git (no remote). Files the secret
  # scan hits are left out and named in the journal. Rollback: systemctl --user disable --now root-snapshot.timer
  systemd.user.services.root-snapshot = {
    Unit.Description = "Snapshot the vpn root agent materials into local history";
    Service = {
      Type = "oneshot";
      ExecStart = "${pkgs.bash}/bin/bash /home/lux/Documents/projects/vpn/_local/tools/root-snapshot/root-snapshot.sh";
      Environment = ["PATH=/etc/profiles/per-user/lux/bin:/run/current-system/sw/bin"];
      TimeoutStartSec = "10min";
      Nice = 10;
    };
  };
  systemd.user.timers.root-snapshot = {
    Unit.Description = "Daily snapshot of the vpn root agent materials";
    Timer = {
      OnCalendar = "daily";
      Persistent = true;
      RandomizedDelaySec = "15min";
    };
    Install.WantedBy = ["timers.target"];
  };

  # Study stream (dispatcher): collectors through the agent browser, the Outlook calendar, Super Productivity sync and
  # the stale-source notice. Every unit exits 0 when there is nothing to do (no recipe, no calendar link, no items).
  # Rollback: systemctl --user disable --now study-collect.timer study-ics-pull.timer study-sync.timer study-check-stale.timer
  systemd.user.services.study-collect = {
    Unit.Description = "Collect study data through the agent browser (sources without a recipe are skipped)";
    Service = {
      Type = "oneshot";
      ExecStart = "${dispatcherWork} study collect --all";
      # `work study collect` starts `claude -p` (system profile) and the browser MCP server (this same `work`, the
      # browser-enabled package).
      Environment = [
        "STUDY_WORK_BIN=${dispatcherWork}"
        "PATH=/run/wrappers/bin:/etc/profiles/per-user/%u/bin:/run/current-system/sw/bin"
      ];
      TimeoutStartSec = "2h";
      Nice = 10;
    };
  };
  systemd.user.timers.study-collect = {
    Unit.Description = "Collect study data every morning";
    Timer = {
      OnCalendar = "*-*-* 07:30:00";
      Persistent = true;
    };
    Install.WantedBy = ["timers.target"];
  };

  systemd.user.services.study-ics-pull = {
    Unit = {
      Description = "Read the published Outlook calendar into the study store";
      ConditionPathExists = "%h/.config/dispatcher/study-ics-url";
    };
    Service = {
      Type = "oneshot";
      ExecStart = "${dispatcherWork} study ics-pull";
    };
  };
  systemd.user.timers.study-ics-pull = {
    Unit.Description = "Read the Outlook calendar every 6 hours";
    Timer = {
      OnBootSec = "5min";
      OnUnitActiveSec = "6h";
    };
    Install.WantedBy = ["timers.target"];
  };

  systemd.user.services.study-sync = {
    Unit.Description = "Push study deadlines to Super Productivity (queued while it is closed)";
    Service = {
      Type = "oneshot";
      ExecStart = "${dispatcherWork} study sync --apply";
    };
  };
  systemd.user.timers.study-sync = {
    Unit.Description = "Sync study deadlines every 30 minutes";
    Timer = {
      OnBootSec = "3min";
      OnUnitActiveSec = "30min";
    };
    Install.WantedBy = ["timers.target"];
  };

  systemd.user.services.study-check-stale = {
    Unit.Description = "Tell the phone when a configured study source has not been refreshed for 48 hours";
    Service = {
      Type = "oneshot";
      ExecStart = "${dispatcherWork} study check-stale";
    };
  };
  systemd.user.timers.study-check-stale = {
    Unit.Description = "Check study sources for staleness every morning";
    Timer = {
      OnCalendar = "*-*-* 09:30:00";
      Persistent = true;
    };
    Install.WantedBy = ["timers.target"];
  };

  programs.yazi = {
    enable = true;
    enableZshIntegration = true;
    shellWrapperName = "y";

    plugins = with pkgs.yaziPlugins; {
      full-border = {
        package = full-border;
        setup = true;
      };
      git = {
        package = git;
        setup = true;
      };
      inherit chmod smart-enter compress;
    };

    settings = {
      plugin.prepend_fetchers = [
        {
          url = "*";
          run = "git";
          group = "git";
        }
        {
          url = "*/";
          run = "git";
          group = "git";
        }
      ];

      opener = {
        edit = [
          {
            run = ''nvim %s'';
            block = true;
            desc = "Edit in nvim";
          }
        ];
        image = [
          {
            run = ''imv %s'';
            orphan = true;
            desc = "Open image in imv";
          }
        ];
        pdf = [
          {
            run = ''zathura %s'';
            orphan = true;
            desc = "Open PDF in zathura";
          }
        ];
        torrent = [
          {
            run = ''torrent-add %s'';
            orphan = true;
            desc = "Send to homelab qBittorrent";
          }
        ];
      };

      open.prepend_rules = [
        {
          mime = "image/*";
          use = "image";
        }
        {
          mime = "application/pdf";
          use = "pdf";
        }
        {
          mime = "application/x-bittorrent";
          use = "torrent";
        }
        {
          url = "*.torrent";
          use = "torrent";
        }
      ];
    };

    keymap = {
      mgr.prepend_keymap = [
        {
          on = "l";
          run = "plugin smart-enter";
          desc = "Enter the child directory, or open the file";
        }
        {
          on = ["c" "m"];
          run = "plugin chmod";
          desc = "Chmod on selected files";
        }
        {
          on = ["c" "a"];
          run = "plugin compress";
          desc = "Compress selected files";
        }
      ];
    };

    extraPackages = with pkgs; [
      unrar
      p7zip
      unar
      ffmpegthumbnailer
      poppler-utils
    ];
  };

  home.pointerCursor = {
    enable = true;
    package = pkgs.bibata-cursors;
    name = "Bibata-Original-Classic";
    size = 24;
    gtk.enable = true;
    x11.enable = true;
  };

  gtk = {
    enable = true;
    colorScheme = "dark";
    theme = {
      package = pkgs.adw-gtk3;
      name = "adw-gtk3-dark";
    };
    gtk4.theme = null;
    iconTheme = {
      package = pkgs.papirus-icon-theme;
      name = "Papirus-Dark";
    };
    # DMS's colours (it writes dank-colors.css). With this import in a symlinked
    # gtk.css, DMS counts GTK as set up and never rewrites the file.
    gtk3.extraCss = gtkCss "gtk-3.0";
    gtk4.extraCss = gtkCss "gtk-4.0";
  };
  # A plain gtk.css may exist from before; the link replaces it.
  xdg.configFile."gtk-3.0/gtk.css".force = true;
  xdg.configFile."gtk-4.0/gtk.css".force = true;

  dconf.settings."org/gnome/desktop/interface" = {
    color-scheme = "prefer-dark";
    gtk-theme = "adw-gtk3-dark";
    icon-theme = "Papirus-Dark";
    cursor-theme = "Bibata-Original-Classic";
    cursor-size = 24;
  };

  qt = {
    enable = true;
    platformTheme.name = "qtct";
  };

  # force: DMS's icon theme setting and its "apply Qt" button replace these
  # symlinks with files, which would otherwise block the next activation.
  xdg.configFile."qt5ct/qt5ct.conf" = {
    text = qtctConf "5";
    force = true;
  };
  xdg.configFile."qt6ct/qt6ct.conf" = {
    text = qtctConf "6";
    force = true;
  };

  # DMS's lock screen authenticates against PAM `login`, which takes the
  # YubiKey (hosts/legion/configuration.nix), instead of generating its own
  # password-only service. A config.d partial rather than a settings.json, so
  # the Settings UI keeps writing everything else; DMS only rewrites a partial
  # whose keys change, and merges it over settings.json.
  xdg.configFile."dms/config.d/lock.json".text = builtins.toJSON {
    lockPamExternallyManaged = true;
  };
  # DMS defaults to no idle lock, no screen-off and no lock before suspend;
  # with hypridle gone, nothing else does it. Seconds, from the values the
  # Power tab offers; these keys show as managed there. Suspend stays manual.
  xdg.configFile."dms/config.d/power.json".text = builtins.toJSON {
    lockBeforeSuspend = true;
    acLockTimeout = 600;
    acMonitorTimeout = 900;
    batteryLockTimeout = 300;
    batteryMonitorTimeout = 600;
  };
  # The neovim colour template, off by default; it writes into dotfiles/nvim
  # (gitignored there). The Settings toggle no longer sticks while this is set.
  xdg.configFile."dms/config.d/theme.json".text = builtins.toJSON {
    matugenTemplateNeovim = true;
  };

  xdg.mimeApps = let
    zed = "dev.zed.Zed.desktop";
    imv = "imv-dir.desktop";
    zathura = "org.pwmt.zathura-pdf-mupdf.desktop";
    office = "onlyoffice-desktopeditors.desktop";
    archive = "org.gnome.FileRoller.desktop";
    browser = "zen-beta.desktop";
    assoc = app: types: lib.genAttrs types (_: app);
  in {
    enable = true;
    defaultApplications =
      assoc zed [
        "text/plain"
        "text/markdown"
        "text/x-log"
        "text/x-python"
        "text/x-shellscript"
        "application/x-shellscript"
        "text/x-csrc"
        "text/x-chdr"
        "text/x-c++src"
        "text/x-c++hdr"
        "text/x-csharp"
        "text/x-go"
        "text/x-lua"
        "text/x-nix"
        "text/x-makefile"
        "text/css"
        "text/javascript"
        "application/javascript"
        "application/json"
        "application/x-yaml"
        "application/yaml"
        "application/toml"
        "application/xml"
        "text/xml"
        "application/sql"
        "text/x-patch"
        "text/x-diff"
        "text/x-dockerfile"
        "text/x-rust"
        "text/x-java"
        "text/x-typescript"
        "text/vnd.trolltech.linguist"
        "text/x-go-mod"
        "application/x-bat"
        "application/x-desktop"
      ]
      // assoc imv [
        "image/png"
        "image/jpeg"
        "image/gif"
        "image/webp"
        "image/svg+xml"
        "image/bmp"
        "image/tiff"
        "image/avif"
        "image/heic"
        "image/heif"
        "image/jxl"
        "image/x-icon"
        "image/vnd.microsoft.icon"
      ]
      // assoc "mpv.desktop" [
        "video/mp4"
        "video/x-matroska"
        "video/webm"
        "video/quicktime"
        "video/x-msvideo"
        "video/mpeg"
        "audio/mpeg"
        "audio/flac"
        "audio/ogg"
        "audio/wav"
        "audio/x-wav"
        "audio/mp4"
        "audio/opus"
        "audio/aac"
        "audio/x-opus+ogg"
        "audio/x-vorbis+ogg"
        "audio/x-flac+ogg"
        "audio/x-m4a"
        "audio/webm"
        "audio/x-matroska"
        "audio/x-flac"
        "audio/x-aiff"
        "audio/x-ms-wma"
        "video/ogg"
        "video/mp2t"
        "video/x-flv"
        "video/3gpp"
        "video/x-ms-wmv"
      ]
      // assoc zathura [
        "application/pdf"
        "application/epub+zip"
        "application/x-mobipocket-ebook"
        "application/x-fictionbook"
      ]
      // assoc "org.pwmt.zathura-djvu.desktop" ["image/vnd.djvu" "image/x-djvu"]
      // assoc "org.pwmt.zathura-ps.desktop" ["application/postscript"]
      // assoc "org.pwmt.zathura-cb.desktop" ["application/vnd.comicbook+zip" "application/vnd.comicbook-rar"]
      // assoc office [
        "text/csv"
        "application/rtf"
        "application/msword"
        "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
        "application/vnd.oasis.opendocument.text"
        "application/vnd.ms-excel"
        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
        "application/vnd.oasis.opendocument.spreadsheet"
        "application/vnd.ms-powerpoint"
        "application/vnd.openxmlformats-officedocument.presentationml.presentation"
        "application/vnd.oasis.opendocument.presentation"
      ]
      // assoc archive [
        "application/zip"
        "application/x-tar"
        "application/gzip"
        "application/x-compressed-tar"
        "application/x-7z-compressed"
        "application/vnd.rar"
        "application/x-rar"
        "application/x-xz"
        "application/x-xz-compressed-tar"
        "application/zstd"
        "application/x-zstd-compressed-tar"
        "application/x-bzip2"
        "application/x-bzip2-compressed-tar"
        "application/x-iso9660-image"
        "application/x-cd-image"
      ]
      // assoc "torrent-add.desktop" ["application/x-bittorrent" "x-scheme-handler/magnet"]
      // assoc "thunar.desktop" ["inode/directory"]
      // assoc "dbeaver.desktop" ["application/x-sqlite3" "application/vnd.sqlite3"]
      // assoc browser [
        "text/html"
        "application/xhtml+xml"
        "x-scheme-handler/http"
        "x-scheme-handler/https"
        "x-scheme-handler/chrome"
        "x-scheme-handler/mailto"
        "application/x-extension-htm"
        "application/x-extension-html"
        "application/x-extension-shtml"
        "application/x-extension-xhtml"
        "application/x-extension-xht"
      ]
      // {
        "x-scheme-handler/tg" = "org.telegram.desktop.desktop";
        "x-scheme-handler/tonsite" = "org.telegram.desktop.desktop";
        "x-scheme-handler/discord" = "discord.desktop";
        "x-scheme-handler/claude-cli" = "claude-code-url-handler.desktop";
        "application/vnd.microsoft.portable-executable" = "steam.desktop";
      };
  };
  xdg.configFile."mimeapps.list".force = true;

  xdg.desktopEntries.torrent-add = {
    name = "Send to homelab qBittorrent";
    exec = "torrent-add %U";
    mimeType = ["application/x-bittorrent" "x-scheme-handler/magnet"];
    noDisplay = true;
  };

  # Local chat model: llama.cpp (Vulkan build; the CUDA one is not in the binary cache) serving its web UI on
  # 127.0.0.1:8091. Not started at login, since the model holds ~5 GB of VRAM: the "Local LLM" launcher entry starts it
  # and opens the UI, "Stop Local LLM" frees the GPU, and llm-chat-idle stops it after 20 minutes without a request.
  # The GGUF is downloaded by hand into ~/.local/share/llm/models. Sampling is the model card's non-thinking preset.
  systemd.user.services.llm-chat = {
    Unit.Description = "Local LLM chat (llama.cpp web UI)";
    Service = {
      ExecStart = lib.escapeShellArgs [
        (lib.getExe' pkgs.llama-cpp-vulkan "llama-server")
        "--model"
        "%h/.local/share/llm/models/Qwen3.5-9B-Defiant-Fable-IQ4_XS.gguf"
        "--alias"
        "fable-9b"
        "--host"
        "127.0.0.1"
        "--port"
        "8091"
        "--metrics"
        "--ctx-size"
        "16384"
        "--parallel"
        "1"
        # --fit misjudges free VRAM under PRIME sync (it left every layer on the CPU, 4.5 tok/s). 24 of 32 layers ran
        # out of VRAM mid-reply once a browser was open; 20 measured 13 tok/s with ~1.1 GB to spare.
        "--fit"
        "off"
        "--n-gpu-layers"
        "20"
        "--reasoning"
        "off"
        "--temp"
        "0.7"
        "--top-p"
        "0.8"
        "--top-k"
        "20"
        "--min-p"
        "0"
        "--presence-penalty"
        "1.5"
      ];
      Restart = "on-failure";
      RestartSec = 5;
    };
  };

  systemd.user.services.llm-chat-idle = {
    Unit = {
      Description = "Stop llm-chat after 20 idle minutes";
      BindsTo = ["llm-chat.service"];
      After = ["llm-chat.service"];
    };
    Service = {
      Environment = ["PATH=${lib.makeBinPath [pkgs.curl pkgs.gnugrep pkgs.systemd pkgs.coreutils]}"];
      ExecStart = pkgs.writeShellScript "llm-chat-idle" ''
        last="" idle=0
        while sleep 60; do
          m=$(curl -sf http://127.0.0.1:8091/metrics) || continue
          cur=$(grep -E '^llamacpp:(prompt_tokens_total|tokens_predicted_total|requests_processing) ' <<<"$m")
          if [ "$cur" = "$last" ] && ! grep -q '^llamacpp:requests_processing [1-9]' <<<"$m"; then
            idle=$((idle + 1))
          else
            idle=0 last=$cur
          fi
          [ "$idle" -ge 20 ] && exec systemctl --user stop llm-chat.service
        done
      '';
    };
    Install.WantedBy = ["llm-chat.service"];
  };

  xdg.desktopEntries.llm-chat = {
    name = "Local LLM";
    comment = "Fable 9B via llama.cpp";
    exec = "${pkgs.writeShellScript "llm-chat-open" ''
      systemctl --user start llm-chat.service
      for _ in $(seq 120); do
        ${lib.getExe pkgs.curl} -sf http://127.0.0.1:8091/health >/dev/null && break
        sleep 1
      done
      exec xdg-open http://127.0.0.1:8091
    ''}";
    icon = "utilities-terminal";
    categories = ["Utility"];
  };

  xdg.desktopEntries.llm-chat-stop = {
    name = "Stop Local LLM";
    comment = "Unload the model and free the GPU";
    exec = "systemctl --user stop llm-chat.service";
    icon = "process-stop";
    categories = ["Utility"];
  };

  xdg.configFile."nvim" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/nvim";
    force = true;
  };

  xdg.dataFile."nvim/site/parser".source = "${nvimGrammars}/parser";
  xdg.dataFile."nvim/nix/nvim-treesitter".source = pkgs.vimPlugins.nvim-treesitter;

  programs.git = {
    enable = true;
    settings = {
      user.name = "lux";
      user.email = "rakhmatullin.damir@tutamail.com";
      init.defaultBranch = "main";
      pull.rebase = true;
    };
  };

  programs.lazygit = {
    enable = true;
    settings = {
      gui.nerdFontsVersion = "3";
      os.editPreset = "nvim-remote";
      git.diffRenderers = [
        {command = "delta --{{colorScheme}} --paging=never";}
      ];
    };
  };

  home.packages = lib.mkBefore (with pkgs; let
    system = pkgs.stdenv.hostPlatform.system;

    apps = [
      # The voxtype CLI, and voxtype-audio-bridge, which the OSD finds on PATH
      # for its level meter and waveform.
      voxtype-vulkan
      chromium
      inputs.zen-browser.packages.${system}.default
      telegram-desktop
      discordFixed
      obsidian
      obsidian-plugins
      onlyoffice-desktopeditors
      bitwarden-cli
      super-productivity
      localsend
      qbittorrent
      mpv
      imv
      thunar
      file-roller
      zed-editor
      dbeaver-bin
      (writeTextDir "share/mime/packages/go-mod.xml" ''
        <?xml version="1.0" encoding="UTF-8"?>
        <mime-info xmlns="http://www.freedesktop.org/standards/shared-mime-info">
          <mime-type type="text/x-go-mod">
            <comment>Go module file</comment>
            <sub-class-of type="text/plain"/>
            <glob pattern="go.mod"/>
            <glob pattern="go.sum"/>
            <glob pattern="go.work"/>
          </mime-type>
        </mime-info>
      '')
    ];

    games = [
      protonup-qt
      inputs.elyprismlauncher.packages.${system}.default
      (import inputs.creamlinux-installer {inherit pkgs;})
    ];

    cli = [
      shellcheck
      shfmt
      ripgrep
      fd
      bat
      eza
      jq
      btop
      dust
      nitch
      wget
      zip
      unzip
      openssl
      exiftool
      ffmpeg
      imagemagick
      yt-dlp
      wl-clipboard
      grim
      slurp
      zellij
      zellij-pick
      zellij-scratch
      torrent-add
      deploy-homelab
      deploy-homelab-pw
      tealdeer
      delta
      restic
      yubikey-manager
      keyhints
      life-break
      sp-sync
      wtype
      inputs.clin.packages.${system}.default
    ];

    network = [
      dnsutils
      mtr
      tcpdump
      traceroute
    ];

    dev = [
      go
      gopls
      goimports
      nodejs_22
      gcc
      gh
      alejandra
      stylua
      lua-language-server
      marksman
      markdownlint-cli2
      gofumpt
      golangci-lint
      statix
      vscode-langservers-extracted
      yaml-language-server
    ];

    theming = [
      adwaita-icon-theme
      gnome-themes-extra
    ];
  in
    apps ++ games ++ cli ++ network ++ dev ++ theming);
}
