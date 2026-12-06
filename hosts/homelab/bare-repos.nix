# The bare repos in /home/lux/repos (4.3b) serve locked flake inputs by commit: legion's
# `nh os switch` / nixos-agent-switch and deploy-homelab fetch `git+ssh://…?rev=<sha>`.
# Over ssh git speaks protocol v0 here, and upload-pack then refuses any commit that is not a
# ref tip ("Server does not allow request for unadvertised object") as soon as main moves past
# the locked rev. Allow every commit reachable from a ref: that serves only what a clone of the
# repo would already get.
{
  programs.git = {
    enable = true;
    config.uploadpack.allowReachableSHA1InWant = true;
  };
}
