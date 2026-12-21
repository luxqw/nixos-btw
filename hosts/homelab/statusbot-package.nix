# statusbot (./statusbot): `statusbot check` and `statusbot send`, the one send path of the host's scripts and units.
{pkgs}:
pkgs.buildGoModule {
  pname = "statusbot";
  version = "1";
  src = ./statusbot;
  vendorHash = null;
  meta.mainProgram = "statusbot";
}
