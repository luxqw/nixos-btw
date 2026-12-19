# T3 Code: the release pin (./t3code-nightly.nix) and the server build, shared so legion (the client, sp-sync's `t3`) and
# homelab (the t3auto server, nixos-private) always run one build.
{
  pkgs,
  inputs,
}: let
  t3Pkgs = inputs.t3-code-nix.packages.${pkgs.stdenv.hostPlatform.system};
  release = import ./t3code-nightly.nix;
in {
  inherit t3Pkgs release;
  # Newer server builds bundle a Vulkan transcriber and musl twins of glibc
  # modules; the musl ones never load on NixOS.
  server = (t3Pkgs.t3code-server-nightly.override {inherit release;}).overrideAttrs (old: {
    buildInputs = old.buildInputs ++ [pkgs.vulkan-loader];
    autoPatchelfIgnoreMissingDeps = ["libc.musl-x86_64.so.1"];
  });
}
