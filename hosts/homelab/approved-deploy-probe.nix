# Acceptance A1 of the approved-commit homelab deploy (4.4): a harmless change that proves one
# owner signature deploys a committed nixos-btw revision through nixos-approved-deploy@.service.
# It only adds /etc/approved-deploy-probe.
{
  environment.etc."approved-deploy-probe".text = "A1 2026-12-09\n";
}
