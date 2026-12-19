# T3 Code nightly, pinned here because t3-code-nix bumps its own pin rarely.
# Bump: new tag from github.com/pingdotgg/t3code/releases, then
# `nix store prefetch-file <url>` for both assets.
let
  version = "0.1.18-nightly.20261221.6587";
  tag = "v${version}";
  base = "https://github.com/pingdotgg/t3code/releases/download/${tag}";
in {
  inherit version tag;
  client.x86_64-linux = {
    url = "${base}/T3-Code-Nightly-x86_64.AppImage";
    hash = "sha256-Xd5DavoDbJx5wMX3BOawTcIUrdIWHNVju/Yzgcja7mQ=";
  };
  server.x86_64-linux = {
    url = "${base}/t3-${version}-linux-x64.tar.gz";
    hash = "sha256-E/thW8d1kOByCJFX4ZIQ+81DXH3VWWRNZIYAMjbAY0c=";
  };
}
