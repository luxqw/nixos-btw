# Dispatcher stage 1d on homelab (docs/p6-spec.md P3, P8, P10), written by deploy/p6-deploy.sh. Remove the import in
# configuration.nix and this file to go back; the gateway keeps its data either way.
{config, ...}: {
  services.dispatcher-gateway.approval = {
    enable = true;
    rpId = "homelab.tail9d9e5b.ts.net";
    origin = "https://homelab.tail9d9e5b.ts.net:8443";
    serve = true;
    # 4.2a: the approval page `/` on :8443 is public via Tailscale Funnel; enrolment stays tailnet-only on enrolServePort
    # (default 8445). Rollback: funnel = false + deploy-homelab (the page goes back to tailnet-only serve).
    funnel = true;
    # 4.1 (audit H1): owner GitHub login on every approval route. A separate OAuth App ("dispatcher approvals"), callback
    # https://homelab.tail9d9e5b.ts.net:8443/login/callback; the client secret comes from agenix via LoadCredential.
    login = {
      enable = true;
      githubClientId = "Ov23liOZoxwIYUHEbd3D";
      githubUserId = 190406525;
      githubLogin = "luxqw";
      clientSecretFile = config.age.secrets.dispatcher-approval-github.path;
    };
  };
  # snapshot.enable defaults to true: nightly 02:30, newest 7 kept, OnFailure notify-telegram@
}
