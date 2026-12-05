# openNutrition server (Next.js 16, standalone output), v0.3.0. Used by ./opennutrition.nix.
# Laid out as upstream's Dockerfile `app` image: server.js with .next/static, public and drizzle next to it. The
# standalone server changes into its own folder, so drizzle/ (migrations) and seed/ resolve inside the store.
{
  lib,
  buildNpmPackage,
  fetchFromGitHub,
  nodejs_22,
  makeWrapper,
}:
buildNpmPackage (finalAttrs: {
  pname = "opennutrition";
  version = "0.3.0";

  src = fetchFromGitHub {
    owner = "DuarteSantos8";
    repo = "openNutrition";
    rev = "c392ec64a3ad0995b4a7bfc0b55d47660a0b06c6"; # v0.3.0
    hash = "sha256-Pam9SY2IGRrfY2xX9xbQh9BGbRBl9kt55lD+5AA0d+w=";
  };

  nodejs = nodejs_22;
  npmDepsHash = "sha256-HQJ7VQN4nrmFjs/oNRqx1Hp4fpgbjCjkiiC2C6r5+p8=";
  nativeBuildInputs = [makeWrapper];

  env = {
    NEXT_TELEMETRY_DISABLED = "1";
    NEXT_PUBLIC_APP_VERSION = finalAttrs.version;
  };

  # The seed and invite commands are TypeScript run with tsx (a dev dependency). Bundle them with the esbuild that
  # tsx brings, so the runtime tree needs no dev dependencies; postgres stays external (the standalone server ships it).
  postBuild = ''
    for s in seed invite; do
      node_modules/.bin/esbuild scripts/$s.ts --bundle --platform=node --format=esm --target=node22 \
        --tsconfig=tsconfig.json --external:postgres --external:@electric-sql/pglite \
        --banner:js="import { createRequire } from 'node:module'; const require = createRequire(import.meta.url);" \
        --outfile=.next/standalone/tools/$s.mjs
    done
  '';

  installPhase = ''
    runHook preInstall
    app=$out/share/opennutrition
    mkdir -p $app/.next $out/bin
    cp -r .next/standalone/. $app/
    cp -r .next/static $app/.next/static
    cp -r public drizzle seed $app/
    # Next's runtime cache would go into the read-only store; nothing in this app writes it (no ISR, no next/image).
    rm -rf $app/.next/cache
    # sharp traces both libc variants; this host is glibc.
    rm -rf $app/node_modules/@img/*linuxmusl*
    makeWrapper ${lib.getExe nodejs_22} $out/bin/opennutrition --add-flags $app/server.js
    # Run from the app folder: seed reads ./seed, both open the database at $DATABASE_URL.
    for s in seed invite; do
      makeWrapper ${lib.getExe nodejs_22} $out/bin/opennutrition-$s --chdir $app --add-flags $app/tools/$s.mjs
    done
    runHook postInstall
  '';

  meta = {
    description = "Self-hosted food diary (openNutrition)";
    homepage = "https://github.com/DuarteSantos8/openNutrition";
    license = lib.licenses.agpl3Plus;
    mainProgram = "opennutrition";
  };
})
