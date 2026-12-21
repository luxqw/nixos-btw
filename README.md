# nixos-btw

My NixOS flake. Two hosts:

- `legion`: laptop, niri and DMS desktop, home-manager.
- `homelab`: home server (media, photos, documents, backups, Caddy, Gatus).

| Path | What |
|---|---|
| `hosts/<host>/` | one directory per machine; `hosts/common/` is shared code |
| `modules/` | modules both hosts import |
| `dotfiles/` | live configs, symlinked by home-manager |
| `secrets/` | [agenix](https://github.com/ryantm/agenix) ciphertext only, see `secrets/README.md` |

This is a personal config without support. It does not build elsewhere as it is: two inputs are private and the secrets are
encrypted to my keys. Take the parts you like.

After cloning, turn on the push guard: `git config core.hooksPath .githooks`. It scans what goes to `origin` with gitleaks
and refuses without its private rules; `.githooks/pre-push` says where they live.
