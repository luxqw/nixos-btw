# Nouveau with the patches PengVIn's Vulkan driver (NVK) needs. It installs to updates/, which wins over the kernel's own.
# The module follows the kernel: if a kernel update breaks a patch, this build stops. Then take a newer `rev`,
# or drop the nouveau specialisation.
{
  lib,
  stdenv,
  fetchgit,
  git,
  kmodigest,
  kernel,
}:
stdenv.mkDerivation {
  pname = "nouveau-nvk";
  inherit (kernel) version src;

  patchset = fetchgit {
    url = "https://oak.radicle.garden/z2K8fticzSEZb5PF9YDFk2GHY3V3b.git";
    rev = "149cd17dafac8f2fd6c04a66b6559f3195464c99";
    sparseCheckout = ["patches/nvidia"];
    hash = "sha256-VAsPUFTMaiGUPPib/ToFw2AtlXHYhBL/dETLNJ9CGkY=";
  };

  nativeBuildInputs = kernel.moduleBuildDependencies ++ [git];
  hardeningDisable = ["pic" "format"];

  unpackPhase = ''
    runHook preUnpack
    mkdir linux
    tar -xf $src -C linux --strip-components=1 --wildcards '*/drivers/gpu/drm/nouveau' '*/include/uapi/drm/nouveau_drm.h'
    runHook postUnpack
  '';

  # Applied before the patch set: brightness of the laptop's own screen, which Nouveau cannot set on this card.
  patches = [./nouveau-backlight.patch];
  patchFlags = ["-p1" "-d" "linux"];

  dontConfigure = true;

  buildPhase = ''
    runHook preBuild
    bash $patchset/patches/nvidia/build-nouveau.sh linux nouveau.ko \
      ${kernel.dev}/lib/modules/${kernel.modDirVersion}/build $NIX_BUILD_CORES
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    install -Dm644 nouveau.ko $out/lib/modules/${kernel.modDirVersion}/updates/nouveau.ko
    runHook postInstall
  '';

  # The system build merges a certificate from every module outside the kernel. After fixup, which may still strip the file.
  postFixup = ''
    ${lib.getExe kmodigest} $out/lib/modules/${kernel.modDirVersion}/updates/nouveau.ko
  '';

  meta.platforms = ["x86_64-linux"];
}
