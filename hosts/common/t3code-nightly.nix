# T3 Code nightly, pinned here because t3-code-nix bumps its own pin rarely.
# Bump: new tag from github.com/pingdotgg/t3code/releases, then
# `nix store prefetch-file <url>` for both assets.
let
  version = "0.1.19-nightly.20261228.6911";
  tag = "v${version}";
  base = "https://github.com/pingdotgg/t3code/releases/download/${tag}";
in {
  inherit version tag;
  client.x86_64-linux = {
    url = "${base}/T3-Code-Nightly-x86_64.AppImage";
    hash = "sha256-V57mdoe+ceGeRcbkvZvA09iipcnS/oi0OqFZ0aZL5Bo=";
  };
  server.x86_64-linux = {
    url = "${base}/t3-${version}-linux-x64.tar.gz";
    hash = "sha256-6SOEiKMYZeO0mrX0/toEsGc9fvqaLQ5zJTgRwR45rAs=";
  };
}
