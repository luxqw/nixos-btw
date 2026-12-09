let
  lux = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIE/1YvuBqo5bySoS2EczLFGNzx8ONDJqeibq6O8n4KiG lux@nixos";
  homelab = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIItAd+Zf3tM9hJbLr+QnBLmcJWB0JFzw9Al8zWLvzepq root@homelab";

  rules = dir: publicKeys:
    map (name: {
      name = "${dir}/${name}";
      value = {inherit publicKeys;};
    })
    (builtins.filter
      (name: builtins.match ".*\\.age" name != null)
      (builtins.attrNames (builtins.readDir (./. + "/${dir}"))));
in
  builtins.listToAttrs (rules "wg" [lux] ++ rules "legion" [lux] ++ rules "homelab" [lux homelab])
  // {
    # A new secret has no file yet, so `rules` cannot derive its recipients: name them here for `agenix -e` (same as rules).
    "homelab/dispatcher-telegram-api.age".publicKeys = [lux homelab];
    "homelab/dispatcher-karakeep.age".publicKeys = [lux homelab];
    # life tracking 08 stage 2: the openGym webhook signing secret and read token (the owner makes them after stage 1)
    "homelab/dispatcher-opengym-webhook.age".publicKeys = [lux homelab];
    "homelab/dispatcher-opengym-token.age".publicKeys = [lux homelab];
    # life tracking 10 stage 2: the gateway's openNutrition read token (the owner makes it in the app after stage 1)
    "homelab/dispatcher-opennutrition-token.age".publicKeys = [lux homelab];
    # vpn digest: the Grafana alerting bot token, so the send step posts from homelab (hosts/homelab/vpn-digest.nix, hasTgToken)
    "homelab/vpn-digest-tg-token.age".publicKeys = [lux homelab];
  }
