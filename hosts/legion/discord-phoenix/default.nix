# Discord's official Rust client, next to the Electron one. Vendored from
# NixOS/nixpkgs#600743 (dba26c616c81), x86_64-linux stable only; linux.nix is
# upstream's. Drop this directory for pkgs.discord-phoenix once it is merged.
# New version: https://updates.discord.com/distributions/phoenix/manifests/latest?channel=stable&platform=linux&arch=x64
# (.full.host_version, .full.package_sha256).
{
  lib,
  callPackage,
  fetchurl,
}: let
  pname = "discord-phoenix";
  version = "2.0.102204";
  common = {
    inherit pname version;
    src = fetchurl {
      name = "${pname}-${version}.distro";
      url = "https://stable.dl2.discordapp.net/distro/phoenix/stable/linux/x64/${version}/full.distro";
      hash = "sha256:5c07dec9a82f8b5510b1d90e95fb71ce053b2c0067a0a7b23f3b4768f601a46b";
    };
    passthru = {};
    meta = {
      description = "Discord's native desktop client";
      homepage = "https://discord.com/";
      license = lib.licenses.unfree;
      sourceProvenance = [lib.sourceTypes.binaryNativeCode];
      platforms = ["x86_64-linux"];
      mainProgram = pname;
    };
  };
in
  callPackage ./linux.nix {
    inherit common;
    desktopName = "Discord Phoenix";
    launcher = "Discord";
    commandLineArgs = [];
    wrapperArgs = "";
    useFHSEnv = true;
    payloadAttrs = finalAttrs: {
      name = "${finalAttrs.pname}-payload-${finalAttrs.version}";
      inherit (finalAttrs) pname version src;
      meta = {inherit (finalAttrs.meta) license platforms sourceProvenance;};
    };
  }
