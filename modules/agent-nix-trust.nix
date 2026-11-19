# lux (the agent shell) must never be a trusted nix user, on any host.
#
# A trusted user is root-equivalent through the nix daemon: it can register store paths with forged
# content, set daemon options (post-build-hook) and use unsigned paths. On legion that would void
# the YubiKey touch of nixos-agent-switch (hosts/legion/agent-switch.nix). On homelab it would give
# the same power over the store that legion trusts through the remote builder and through the
# harmonia cache signature (legion's extra-trusted-public-keys).
#
# trusted-users stays at the nix default (root only) on every host; this module fails the build
# when lux gets back in through trusted-users, extra-trusted-users (by name, `*` or a group lux is
# in) or a free-text nix.extraOptions line.
{
  config,
  lib,
  ...
}: let
  users = config.agentNixTrust.users;
  trustEntries =
    config.nix.settings.trusted-users
    ++ (config.nix.settings.extra-trusted-users or []);
  groupsOf = u: let
    uc =
      lib.attrByPath [u] {
        group = "users";
        extraGroups = [];
      }
      config.users.users;
  in
    [uc.group] ++ uc.extraGroups;
  trustsUser = u:
    lib.any (e:
      e
      == u
      || e == "*"
      || (lib.hasPrefix "@" e && lib.elem (lib.removePrefix "@" e) (groupsOf u)))
    trustEntries;
in {
  options.agentNixTrust.users = lib.mkOption {
    type = lib.types.listOf lib.types.str;
    default = ["lux"];
    description = "Users that must never be trusted nix users (checked by an assertion).";
  };

  config.assertions = [
    {
      assertion = !(lib.any trustsUser users);
      message = "nix trusted-users / extra-trusted-users (${lib.concatStringsSep ", " trustEntries}) trust one of ${lib.concatStringsSep ", " users} (by name, `*` or a group): a trusted nix user is root-equivalent through the nix daemon. See modules/agent-nix-trust.nix.";
    }
    {
      # extraOptions is free text and cannot be evaluated: refuse any trusted-users line in it.
      assertion = !(lib.hasInfix "trusted-users" config.nix.extraOptions);
      message = "nix.extraOptions must not set trusted-users or extra-trusted-users: use nix.settings, which modules/agent-nix-trust.nix checks.";
    }
  ];
}
