{
  config,
  lib,
  pkgs,
  inputs,
  ...
}: let
  nvimGrammars = pkgs.symlinkJoin {
    name = "nvim-treesitter-parsers";
    paths = with pkgs.vimPlugins.nvim-treesitter.grammarPlugins; [
      bash
      go
      json
      lua
      markdown
      markdown_inline
      nix
      yaml
    ];
  };

  goimports = pkgs.runCommandLocal "goimports-${pkgs.gotools.version}" {} ''
    install -Dm755 ${pkgs.gotools}/bin/.goimports-wrapped $out/bin/goimports
  '';

  tmux-sessionizer = pkgs.writeShellApplication {
    name = "tmux-sessionizer";
    runtimeInputs = with pkgs; [tmux fzf findutils coreutils];
    text = ''
      dir=$(find "$HOME/Documents/projects" -mindepth 1 -maxdepth 1 -type d | sort | fzf --reverse) || exit 0
      name=$(basename "$dir" | tr .: __)

      tmux has-session -t "=$name" 2>/dev/null || tmux new-session -ds "$name" -c "$dir"

      if [ -n "''${TMUX-}" ]; then
        tmux switch-client -t "=$name"
      else
        tmux attach-session -t "=$name"
      fi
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
    tasknotes = {
      repo = "callumalpass/tasknotes";
      version = "4.12.5";
      hashes = {
        "main.js" = "sha256-f4K2u//l/0sDxrFYGqGT8SBM1ZcHAO+WQfCV4MJ3vE4=";
        "manifest.json" = "sha256-m+yYiTjGejvKIkJNlGaA4CsOodLDn9hgz8rvNcNyBI0=";
        "styles.css" = "sha256-ILc5tmv0VZYhBJ0dS4BovtgWJwoSdzHka7Yg/zFNWNg=";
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
  qtctConf = dir: ''
    [Appearance]
    color_scheme_path=${config.xdg.configHome}/${dir}/colors/noctalia.conf
    custom_palette=true
    icon_theme=Papirus-Dark
    style=Fusion
  '';
in {
  # ─────────────────────────────── base ───────────────────────────────

  home.username = "lux";
  home.homeDirectory = "/home/lux";

  home.stateVersion = "25.11";

  home.sessionVariables = {
    EDITOR = "nvim";
    VISUAL = "nvim";
  };

  programs.home-manager.enable = true;

  # ─────────────────────────────── shell ──────────────────────────────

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
      # NixOS fpath spans multiple profile generations (thousands of
      # completion files); compinit's full security audit (compaudit)
      # rescanning all of them on every start is most of zsh's startup
      # time. Only pay for the full audit once a day, otherwise fast-load
      # the cached dump.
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
      update = "nh os switch --update";
      nx = "cd /etc/nixos";
    };

    initContent = lib.mkOrder 950 ''
      # NOTE: no extended_glob here -- it turns '#' into a glob repetition
      # operator, which breaks flake refs like /etc/nixos#nixos unless
      # every '#' is quoted.
      setopt no_case_glob
      setopt complete_in_word
      setopt auto_pushd
      setopt pushd_ignore_dups
      unsetopt beep

      # Ctrl+S/Ctrl+Q default to XOFF/XON flow control, which freezes the
      # terminal on a stray Ctrl+S until Ctrl+Q is pressed. Disable it.
      stty -ixon

      # The emacs keymap only has Alt+B/F for word motion; bind the
      # Ctrl+Left/Right sequences foot (and tmux) send as well.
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

  programs.tmux = {
    enable = true;
    baseIndex = 1;
    keyMode = "vi";
    mouse = true;
    escapeTime = 0;
    historyLimit = 2000;

    plugins = with pkgs.tmuxPlugins; [
      {
        plugin = resurrect;
        extraConfig = ''
          set -g @resurrect-processes ':all:'
        '';
      }
      {
        plugin = continuum;
        # status-right has to be set before continuum loads: it appends its
        # autosave hook to whatever status-right is at that point. Colors are
        # @noctalia_* options from the theme sourced at the end of extraConfig.
        extraConfig = ''
          set -g status-left-length 40
          set -g status-left "#[bg=#{@noctalia_primary},fg=#{@noctalia_on_primary},bold] #S #[default] "
          set -g status-right-length 80
          set -g status-right "#[fg=#{@noctalia_on_surface_variant}] #{=/-40/…:pane_current_path} #[bg=#{@noctalia_primary_container},fg=#{@noctalia_on_primary_container}] #H "
          set -g window-status-format " #I #W "
          set -g window-status-current-format " #I #W "
          set -g @continuum-restore 'on'
          set -g @continuum-save-interval '15'
        '';
      }
    ];

    extraConfig = ''
      # Neovim auto-negotiates the Kitty keyboard protocol with foot; without
      # this, tmux doesn't reliably translate that back into its own key
      # names, so root-table Alt binds (M-c etc.) stop matching once nvim has
      # touched the pane and the raw sequence falls through to the shell/nvim.
      set -g extended-keys always

      # mouse=true + keyMode vi means any scroll over a pane silently drops
      # you into copy-mode-vi, which rebinds the whole keytable (Ctrl+C,
      # M-c, etc. stop meaning what you expect) until you press q/Escape.
      # Flash a message on entry/exit so it's never a silent surprise.
      set-hook -g pane-mode-changed 'if -F "#{pane_in_mode}" "display-message \"-- COPY MODE (q/Escape to exit) --\"" "display-message \"-- copy mode exited --\""'

      unbind-key -a -T root

      # unbind-key -a -T root above wipes tmux's built-in mouse bindings too
      # (root table only -- copy-mode-vi's own MouseDrag1Pane/MouseDragEnd1Pane
      # selection binds are untouched). Re-add just the entry points so
      # click-drag still starts a selection.
      bind -n MouseDown1Pane select-pane -t = \; send-keys -M
      bind -n MouseDrag1Pane select-pane -t = \; copy-mode -M
      bind -n MouseDrag1Border resize-pane -M

      set -g pane-border-lines "double"

      set -g renumber-windows on

      bind f display-popup -E -w 60% -h 50% ${lib.getExe tmux-sessionizer}
      bind g display-popup -E -w 90% -h 90% -d "#{pane_current_path}" lazygit

      bind -n M-r source-file ~/.config/tmux/tmux.conf \; display "Config reloaded!"
      bind -n M-s choose-tree -s

      bind -n M-1 select-window -t 1
      bind -n M-2 select-window -t 2
      bind -n M-3 select-window -t 3
      bind -n M-4 select-window -t 4
      bind -n M-5 select-window -t 5
      bind -n M-6 select-window -t 6
      bind -n M-7 select-window -t 7
      bind -n M-8 select-window -t 8
      bind -n M-9 select-window -t 9

      # With extended-keys on, foot reports Alt+Shift+< as CSI 27;4;60~ (the
      # shifted symbol, Shift still set), which tmux names M-S-<, not M-<.
      bind -n 'M-S-<' swap-window -d -t -1
      bind -n 'M-S->' swap-window -d -t +1
      bind -n 'M-S-{' swap-pane -U
      bind -n 'M-S-}' swap-pane -D

      bind -n M-Left select-pane -L
      bind -n M-Right select-pane -R
      bind -n M-Up select-pane -U
      bind -n M-Down select-pane -D

      bind -n M-S-Left resize-pane -L 5
      bind -n M-S-Right resize-pane -R 5
      bind -n M-S-Up resize-pane -U 3
      bind -n M-S-Down resize-pane -D 3

      bind -n M-h split-window -v
      bind -n M-v split-window -h

      bind -n M-Enter new-window
      bind -n M-c kill-pane
      bind -n M-q kill-window
      bind -n M-d detach
      bind -n M-Q confirm-before -p "Kill entire session? (y/n)" kill-session

      bind -T copy-mode-vi v send -X begin-selection
      bind -T copy-mode-vi y send -X copy-pipe-and-cancel "wl-copy || xclip -in -selection clipboard"
      bind -n M-/ copy-mode \; command-prompt -p "(search down)" "send -X search-forward '%%%'"
      bind -n M-? copy-mode \; command-prompt -p "(search up)"   "send -X search-backward '%%%'"

      # Must stay the last line, verbatim: noctalia's tmux template apply.sh
      # rewrites tmux.conf unless this exact line is already at the end.
      source-file -q "$HOME/.config/tmux/themes/noctalia.conf"
    '';
  };

  # ────────────────────────────── desktop ─────────────────────────────

  xdg.configFile."umbriel" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/umbriel";
    force = true;
  };

  programs.foot = {
    enable = true;
    settings = {
      main = {
        font = "Iosevka NF:size=15";
        pad = "4x4";
        # One tmux session per umbriel workspace: named workspaces use their
        # name, unnamed ones ws<idx>; outside umbriel fall back to "main".
        # `.ok?` not `.ok`: the reply is a bare array, and `.ok` on an array
        # is an error that `//` doesn't catch, which emptied $ws.
        shell = "${pkgs.writeShellScript "foot-tmux" ''
          ws=$(umbriel workspaces --json 2>/dev/null \
            | ${pkgs.jq}/bin/jq -r '(.ok? // .)[] | select(.focused) | if .named then .name else "ws\(.index)" end')
          exec tmux new -As "''${ws:-main}"
        ''}";
        include = "${config.home.homeDirectory}/.config/foot/themes/noctalia";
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

  home.activation.seedFootTheme = lib.hm.dag.entryAfter ["writeBoundary"] ''
        theme_file="${config.home.homeDirectory}/.config/foot/themes/noctalia"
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
            run = ''nvim "$@"'';
            block = true;
            desc = "Edit in nvim";
          }
        ];
        image = [
          {
            run = ''imv "$@"'';
            orphan = true;
            desc = "Open image in imv";
          }
        ];
        pdf = [
          {
            run = ''zathura "$@"'';
            orphan = true;
            desc = "Open PDF in zathura";
          }
        ];
        torrent = [
          {
            run = ''qbittorrent "$@"'';
            orphan = true;
            desc = "Open in qBittorrent";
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
          on = "Z";
          run = "shell 'ya emit cd \"$(zoxide query -i)\"' --block --confirm";
          desc = "cd via zoxide";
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
      imagemagick
    ];
  };

  # ─────────────────────────────── theme ──────────────────────────────

  # Colors come from noctalia templates (gtk3/gtk4 noctalia.css, qt*ct
  # colors, kdeglobals); this only picks the base themes they sit on.
  home.pointerCursor = {
    enable = true;
    package = pkgs.bibata-cursors;
    name = "Bibata-Modern-Classic";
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
    # Leave gtk-4.0/gtk.css to noctalia: a gtk4 theme makes home-manager
    # write that file as an import of the theme, replacing noctalia's.
    gtk4.theme = null;
    iconTheme = {
      package = pkgs.papirus-icon-theme;
      name = "Papirus-Dark";
    };
  };

  dconf.settings."org/gnome/desktop/interface" = {
    color-scheme = "prefer-dark";
    gtk-theme = "adw-gtk3-dark";
    icon-theme = "Papirus-Dark";
    cursor-theme = "Bibata-Modern-Classic";
    cursor-size = 24;
  };

  qt = {
    enable = true;
    platformTheme.name = "qtct";
  };

  # Only the pointer to noctalia's palette; the palette file itself is
  # rewritten by noctalia's qt template on every wallpaper change.
  xdg.configFile."qt5ct/qt5ct.conf".text = qtctConf "qt5ct";
  xdg.configFile."qt6ct/qt6ct.conf".text = qtctConf "qt6ct";

  # ─────────────────────────────── files ──────────────────────────────

  # Every common type gets an explicit default: left to mimeinfo.cache,
  # folders and zips opened in zathura's comic reader and images and PDFs
  # in chromium.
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
      // assoc "org.qbittorrent.qBittorrent.desktop" ["application/x-bittorrent" "x-scheme-handler/magnet"]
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
        "x-scheme-handler/discord" = "vesktop.desktop";
        "x-scheme-handler/claude-cli" = "claude-code-url-handler.desktop";
        "application/vnd.microsoft.portable-executable" = "steam.desktop";
        "x-scheme-handler/pttp" = "CiscoPacketTracerPtsa-9.0.1.desktop";
        "application/x-pka" = "CiscoPacketTracer-9.0.1.desktop";
        "application/x-pkt" = "CiscoPacketTracer-9.0.1.desktop";
        "application/x-pkz" = "CiscoPacketTracer-9.0.1.desktop";
        "application/x-pksz" = "CiscoPacketTracer-9.0.1.desktop";
      };
  };
  # Was a hand-edited file; apps that "set themselves as default" now
  # get a read-only list, so changes go here.
  xdg.configFile."mimeapps.list".force = true;

  # ────────────────────────────── editor ──────────────────────────────

  xdg.configFile."nvim" = {
    source = config.lib.file.mkOutOfStoreSymlink "/etc/nixos/dotfiles/nvim";
    force = true;
  };

  xdg.dataFile."nvim/site/parser".source = "${nvimGrammars}/parser";
  xdg.dataFile."nvim/site/pack/nix/start/nvim-treesitter".source = pkgs.vimPlugins.nvim-treesitter;

  # ──────────────────────────────── git ───────────────────────────────

  programs.git = {
    enable = true;
    settings = {
      user.name = "lux";
      user.email = "190406525+luxqw@users.noreply.github.com";
      init.defaultBranch = "main";
      pull.rebase = true;
    };
  };

  programs.lazygit = {
    enable = true;
    settings = {
      gui.nerdFontsVersion = "3";
      # Inside nvim's :LazyGit, `e` opens the file in that same nvim
      # (via $NVIM) instead of nesting a second editor in the float.
      os.editPreset = "nvim-remote";
    };
  };

  # ───────────────────────────── packages ─────────────────────────────

  home.packages = lib.mkBefore (with pkgs; let
    system = pkgs.stdenv.hostPlatform.system;

    apps = [
      chromium
      inputs.zen-browser.packages.${system}.default
      telegram-desktop
      vesktop
      obsidian
      obsidian-plugins
      onlyoffice-desktopeditors
      keepassxc
      bitwarden-cli # noctalia bitwarden plugin (bw serve)
      super-productivity # noctalia super-productivity plugin (REST API)
      localsend
      qbittorrent
      mpv
      imv
      thunar
      file-roller
      zed-editor
      dbeaver-bin
    ];

    games = [
      protonup-qt
      (import inputs.creamlinux-installer {inherit pkgs;})
    ];

    cli = [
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
      tmux-sessionizer
      wtype
      inputs.clin.packages.${system}.default
      inputs.anicli-ru.packages.${system}.default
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
      # numpy/onnxruntime/pillow: noctalia wallpaper_depth can't use its
      # venv on NixOS, so it runs on this interpreter instead.
      (python3.withPackages (ps: with ps; [numpy onnxruntime pillow]))
      gcc
      gh
      nil
      alejandra
      stylua
      lua-language-server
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
