#!/usr/bin/env bash
# Dry run of approved-deploy.sh (the logic of nixos-approved-deploy@) as an ordinary user: real git,
# jq and flock on scratch repositories and state; setpriv, nix, nix-env, nix-store, nvd, systemctl,
# the verifier, the probes and switch-to-configuration are stubs. Touches nothing outside a temp dir.
#
#   bash hosts/homelab/approved-deploy-test.sh
#
# PROBE_PACKAGE=<built config.approvedDeploy.probePackage> also runs the real default probes against
# the stubbed systemctl, ip and curl.
# Single quotes on purpose in the sed programs that edit the stub scripts.
# shellcheck disable=SC2016
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0 passes=0

ok() { passes=$((passes + 1)); }
bad() {
  fails=$((fails + 1))
  echo "FAIL [$current_case] $*"
  [ ! -f "$T/out" ] || sed 's/^/    | /' "$T/out" | tail -n 25
}
eq() { if [ "$2" = "$3" ]; then ok; else bad "$1: expected '$3', got '$2'"; fi; }
has() { if grep -qF -- "$3" <<<"$2"; then ok; else bad "$1: '$3' not in '$2'"; fi; }
hasnt() { if grep -qF -- "$3" <<<"$2"; then bad "$1: '$3' in '$2'"; else ok; fi; }

# ---- scratch repositories ------------------------------------------------------------------------

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
dep_url=ssh://lux@homelab.invalid/home/lux/repos/dispatcher.git

git init -q -b main "$T/dep-src"
echo dep >"$T/dep-src/f"
git -C "$T/dep-src" add f
git -C "$T/dep-src" commit -qm dep
dep_rev=$(git -C "$T/dep-src" rev-parse HEAD)
git clone -q --bare "$T/dep-src" "$T/dep.git"

git init -q -b main "$T/src"
lock() { # <url> <rev>
  jq -n --arg u "$1" --arg r "$2" '{nodes: {dispatcher: {locked: {type: "git", url: $u, rev: $r, ref: "main"}},
    other: {locked: {type: "github", owner: "o", repo: "r", rev: $r}}, root: {inputs: {}}}, root: "root", version: 7}' \
    >"$T/src/flake.lock"
}
commit() {
  git -C "$T/src" add -A
  git -C "$T/src" commit -qm "$1"
  git -C "$T/src" rev-parse HEAD
}
lock "$dep_url" "$dep_rev"
echo one >"$T/src/file"
sha=$(commit good)
lock "$dep_url" 0123456789012345678901234567890123456789
sha_badrev=$(commit bad-input-rev)
lock ssh://lux@homelab.invalid/home/lux/repos/unknown.git "$dep_rev"
sha_unknown=$(commit unknown-input)
git clone -q --bare "$T/src" "$T/src.git"

# ---- stubs ---------------------------------------------------------------------------------------

mkdir -p "$T/bin" "$T/probes"
stub() {
  cat >"$T/bin/$1"
  chmod +x "$T/bin/$1"
}

stub id <<'EOF'
#!/usr/bin/env bash
case "$*" in
  "-u lux" | "-g lux") echo 1000 ;;
  "-u approved-deploy-eval" | "-g approved-deploy-eval") echo 990 ;;
  *) exit 1 ;;
esac
EOF
stub chown <<'EOF'
#!/usr/bin/env bash
echo "chown $*" >>"$T/calls"
EOF
# Logs who a command would run as, with its arguments, then runs it.
stub setpriv <<'EOF'
#!/usr/bin/env bash
uid="" flags=""
while [ $# -gt 0 ]; do
  case $1 in
    --reuid) uid=$2; shift 2 ;;
    --regid) shift 2 ;;
    --*) flags="$flags $1"; shift ;;
    *) break ;;
  esac
done
echo "setpriv uid=$uid$flags :: $*" >>"$T/calls"
[ -e /proc/self/fd/9 ] && echo "LEAK fd9 uid=$uid" >>"$T/calls"
if [ "$uid" = 1000 ] && [ -e "$T/flags/lying-source" ]; then echo "PACKgarbage"; exit 0; fi
exec "$@"
EOF
stub verifier <<'EOF'
#!/usr/bin/env bash
echo "verifier $*" >>"$T/calls"
consume=0
for a in "$@"; do [ "$a" = --consume ] && consume=1; done
say() { printf '{\n "ok": %s,\n "reason": %s,\n "id": "ap-1",\n "consumed": %s\n}\n' "$1" "$2" "$3"; }
if [ -e "$T/flags/verifier-broken" ]; then echo "approved: cannot read" >&2; exit 2; fi
if [ -e "$T/flags/verifier-mute" ]; then exit 0; fi
if [ "$consume" = 0 ] && [ -e "$T/flags/check-refused" ]; then say false "\"$(cat "$T/flags/check-refused")\"" false; exit 1; fi
if [ "$consume" = 1 ] && [ -e "$T/flags/consume-refused" ]; then say false '"consumed"' false; exit 1; fi
say true null "$([ "$consume" = 1 ] && echo true || echo false)"
EOF
stub nix <<'EOF'
#!/usr/bin/env bash
case " $* " in
  *" eval "*)
    echo "nix-eval HOME=$HOME GIT_SSH_COMMAND=${GIT_SSH_COMMAND:-} NIX_USER_CONF_FILES=${NIX_USER_CONF_FILES:-} args: $*" >>"$T/calls"
    cp "$GIT_CONFIG_GLOBAL" "$T/eval-gitconfig"
    if [ -e "$T/flags/eval-hang" ]; then : >"$T/hanging"; sleep 60; fi
    if [ -e "$T/flags/eval-fail" ]; then printf 'error: boom\nTOUCH fake line\n' >&2; exit 1; fi
    if [ -e "$T/flags/eval-wrong" ]; then echo "$T/store/$(printf 'b%.0s' {1..32})-nixos-system-legion-1.drv"; exit 0; fi
    printf '%s' "$T/store/$(printf 'a%.0s' {1..32})-nixos-system-homelab-1.drv"
    ;;
  *" build "*)
    echo "nix-build $*" >>"$T/calls"
    if [ -e "$T/flags/build-fail" ]; then exit 1; fi
    echo "$NEW_SYS"
    ;;
  *) echo "unexpected nix $*" >&2; exit 99 ;;
esac
EOF
stub nix-env <<'EOF'
#!/usr/bin/env bash
echo "nix-env $*" >>"$T/calls"
[ "$1" = -p ] && [ "$3" = --set ] || exit 99
if [ -e "$T/flags/nixenv-fail-prev" ] && [ "$4" = "$PREV_SYS" ]; then exit 1; fi
ln -sfn "$4" "$2"
EOF
stub nix-store <<'EOF'
#!/usr/bin/env bash
case $1 in
  --query) echo "$NEW_SYS" ;;
  --realise) ln -sfn "$2" "$4" ;;
esac
EOF
stub nvd <<'EOF'
#!/usr/bin/env bash
printf '[U.]  #1  foo  1 -> 2\nClosure size: 10 -> 11 (1 path added).\n'
EOF
stub systemctl <<'EOF'
#!/usr/bin/env bash
case "$1" in
  list-units) sed 's/$/ loaded failed failed x/' "$T/failed" ;;
  is-system-running) if [ -s "$T/failed" ]; then echo degraded; exit 1; fi; echo running ;;
  is-active) unit=${*: -1}; [ ! -e "$T/flags/inactive-$unit" ] ;;
  show)
    case "$*" in
      *ActiveState*) cat "$T/flags/unit-state" 2>/dev/null || echo inactive ;;
      *LoadState*) if grep -q orphan <<<"${*: -1}"; then echo not-found; else echo loaded; fi ;;
    esac
    ;;
  reset-failed) grep -vxF "$2" "$T/failed" >"$T/failed.new"; mv "$T/failed.new" "$T/failed" ;;
  start) echo "notify $*" >>"$T/calls" ;;
esac
EOF
stub ip <<'EOF'
#!/usr/bin/env bash
if [ "$1" = -4 ] && [ ! -e "$T/flags/no-route" ]; then echo "default via 10.0.0.1 dev eth0"; fi
EOF
stub curl <<'EOF'
#!/usr/bin/env bash
cat "$T/flags/healthz" 2>/dev/null || printf 200
EOF

# The one probe of the logic cases: fails while $T/flags/probe-fail names the running system.
cat >"$T/probes/canary" <<'EOF'
#!/usr/bin/env bash
cur=$(readlink -f "$T/current")
[ -f "$SNAP/failed-before" ] || { echo "no snapshot"; exit 1; }
if [ -e "$T/flags/probe-fail-$(basename "$cur")" ]; then echo "canary is dead"; exit 1; fi
EOF
chmod +x "$T/probes/canary"

# ---- fixture -------------------------------------------------------------------------------------

new_name="$(printf 'c%.0s' {1..32})-nixos-system-homelab-new"
prev_name="$(printf 'd%.0s' {1..32})-nixos-system-homelab-prev"
export T NEW_SYS="$T/store/$new_name" PREV_SYS="$T/store/$prev_name"
# The script runs some commands under `env -i`, so the stubs carry these themselves.
sed -i "1a export T=$T NEW_SYS=$NEW_SYS PREV_SYS=$PREV_SYS" "$T"/bin/*

mk_system() { # <path> <kind new|prev>
  mkdir -p "$1/bin" "$1/etc/systemd/system"
  : >"$1/etc/systemd/system/nixos-approved-deploy@.service"
  cat >"$1/bin/switch-to-configuration" <<EOF
#!/usr/bin/env bash
echo "switch $2 \$*" >>"\$T/calls"
ln -sfn "$1" "\$T/current"
[ -e /proc/self/fd/9 ] && echo "LEAK fd9 switch" >>"\$T/calls"
if [ -e "\$T/flags/switch-$2-hang" ]; then : >"\$T/hanging"; sleep 60; fi
if [ -e "\$T/flags/switch-$2-adds-failed" ]; then cat "\$T/flags/switch-$2-adds-failed" >>"\$T/failed"; fi
exit "\$(cat "\$T/flags/switch-$2-rc" 2>/dev/null || echo 0)"
EOF
  chmod +x "$1/bin/switch-to-configuration"
}

reset() {
  current_case=$1
  rm -rf "$T/state" "$T/flags" "$T/calls" "$T/failed" "$T/store" "$T/out" "$T/hanging" "$T/current" "$T/profile"
  mkdir -p "$T/state/runs" "$T/flags" "$T/store"
  : >"$T/calls"
  : >"$T/failed"
  : >"$T/store/$(printf 'a%.0s' {1..32})-nixos-system-homelab-1.drv"
  mk_system "$NEW_SYS" new
  mk_system "$PREV_SYS" prev
  ln -s "$PREV_SYS" "$T/current"
  ln -s "$PREV_SYS" "$T/profile"
  probe_dir=$T/probes
  run_timeout=3600
}

script() { # write the script under test with scratch settings
  {
    cat <<EOF
#!/usr/bin/env bash
set -o errexit -o nounset -o pipefail
STATE=$T/state PROFILE=$T/profile CURRENT_SYSTEM=$T/current STORE_DIR=$T/store VERIFIER=$T/bin/verifier
REPO_NAME=nixos-btw REPO_PATH=$T/src.git SOURCE_USER=lux EVAL_USER=approved-deploy-eval
ATTR=nixosConfigurations.homelab.config.system.build.toplevel HOST_NAME=homelab
UNIT_PREFIX=nixos-approved-deploy NOTIFY_TEMPLATE=notify-telegram@
LOCAL_INPUTS='{"$dep_url":{"name":"dispatcher","path":"$T/dep.git"}}'
HOMELAB_HOSTS='["homelab","homelab.invalid"]'
PROBE_DIR=$probe_dir EMPTY_NIX_CONF=/dev/null
RUN_TIMEOUT=$run_timeout CHECK_TIMEOUT=20 IMPORT_TIMEOUT=60 EVAL_TIMEOUT=60 BUILD_TIMEOUT=60
SWITCH_TIMEOUT=100 PROBE_TIMEOUT=2 PROBE_CMD_TIMEOUT=10 PROBE_INTERVAL=1 SETTLE=0 MAX_PACK_BYTES=100000000 KEEP_RUNS=5
EOF
    cat "$here/approved-deploy.sh"
  } >"$T/run.sh"
}

run() { # <run|stop-post> <instance> [invocation]; sets rc
  script
  rc=0
  PATH="$T/bin:$PATH" INVOCATION_ID=${3:-inv1} bash "$T/run.sh" "$1" "$2" >"$T/out" 2>&1 || rc=$?
}

last() { jq -r "$1" "$T/state/last.json" 2>/dev/null; }
calls() { cat "$T/calls"; }
running() { readlink -f "$T/current"; }
profile() { readlink -f "$T/profile"; }
untouched() {
  eq "nothing switched" "$(running)" "$PREV_SYS"
  eq "profile unchanged" "$(profile)" "$PREV_SYS"
  hasnt "no switch" "$(calls)" "switch new"
}
unconsumed() { hasnt "approval not consumed" "$(calls)" "--consume"; }
clean_state() {
  eq "no marker" "$([ -e "$T/state/unverified.json" ] && echo yes || echo no)" no
  eq "no work dirs" "$(find "$T/state" -maxdepth 1 \( -name 'work.*' -o -name snap -o -name pending -o -name prev-root \) | wc -l)" 0
  hasnt "lock descriptor not inherited" "$(calls)" LEAK
}

# ---- cases ---------------------------------------------------------------------------------------

for inst in "" main "${sha:0:39}" "${sha^^}" "$sha.x" "${sha}0" "$sha; id" "../$sha"; do
  reset "bad instance '$inst'"
  run run "$inst"
  eq exit "$rc" 2
  eq "no run record" "$(find "$T/state/runs" -type f | wc -l)" 0
  eq "nothing ran" "$(calls)" ""
done

for reason in no_record commit_mismatch consumed; do
  reset "check refused: $reason"
  echo "$reason" >"$T/flags/check-refused"
  run run "$sha"
  eq exit "$rc" 1
  eq outcome "$(last .outcome)" refused
  has reason "$(last .reason)" "$reason"
  hasnt "no import before approval" "$(calls)" setpriv
  hasnt "no build" "$(calls)" nix-build
  unconsumed
  untouched
  clean_state
done

reset "verifier broken (exit 2)"
: >"$T/flags/verifier-broken"
run run "$sha"
eq outcome "$(last .outcome)" refused
has reason "$(last .reason)" "exit 2"
untouched

reset "verifier exits 0 without a verdict"
: >"$T/flags/verifier-mute"
run run "$sha"
eq outcome "$(last .outcome)" refused
untouched

reset "commit not in the bare repository"
run run 1111111111111111111111111111111111111111
eq exit "$rc" 1
eq outcome "$(last .outcome)" import-failed
unconsumed
untouched
clean_state

reset "lying source stream"
: >"$T/flags/lying-source"
run run "$sha"
eq outcome "$(last .outcome)" import-failed
unconsumed
untouched

reset "local input rev missing"
run run "$sha_badrev"
eq outcome "$(last .outcome)" import-failed
has reason "$(last .reason)" "input dispatcher"
unconsumed

reset "unknown input on this host"
run run "$sha_unknown"
eq outcome "$(last .outcome)" import-failed
has reason "$(last .reason)" "does not name"
unconsumed

reset "eval fails"
: >"$T/flags/eval-fail"
run run "$sha"
eq outcome "$(last .outcome)" eval-failed
has reason "$(last .reason)" "boom TOUCH fake line"
hasnt "no build" "$(calls)" nix-build
unconsumed
untouched
clean_state

reset "eval prints another host's drv"
: >"$T/flags/eval-wrong"
run run "$sha"
eq outcome "$(last .outcome)" eval-failed
unconsumed

reset "build fails"
: >"$T/flags/build-fail"
run run "$sha"
eq outcome "$(last .outcome)" build-failed
unconsumed
untouched
clean_state

reset "built system lacks the unit"
rm "$NEW_SYS/etc/systemd/system/nixos-approved-deploy@.service"
run run "$sha"
eq outcome "$(last .outcome)" build-failed
unconsumed
untouched

reset "no time left to switch safely"
run_timeout=100
run run "$sha"
eq outcome "$(last .outcome)" build-failed
hasnt "no build" "$(calls)" nix-build
unconsumed

reset "consume refused"
: >"$T/flags/consume-refused"
run run "$sha"
eq exit "$rc" 1
eq outcome "$(last .outcome)" consume-refused
eq consumed "$(last .consumed)" false
untouched
clean_state

reset "success"
echo old.service >"$T/failed"
run run "$sha"
eq exit "$rc" 0
eq outcome "$(last .outcome)" deployed
eq state "$(last .state)" deployed
eq sha "$(last .sha)" "$sha"
eq out "$(last .out)" "$NEW_SYS"
eq prev "$(last .prev)" "$PREV_SYS"
eq consumed "$(last .consumed)" true
eq record "$(last .record_id)" ap-1
eq running "$(running)" "$NEW_SYS"
eq profile "$(profile)" "$NEW_SYS"
has diff "$(last .closure_diff)" "1 entries changed; Closure size"
eq probes "$(last '.probes | map(.ok) | all')" true
eq "input recorded" "$(last '.inputs[0].rev')" "$dep_rev"
eq "history lines" "$(wc -l <"$T/state/history.jsonl")" 1
eq "last.json readable" "$(stat -c %a "$T/state/last.json")" 644
eq "run record readable" "$(stat -c %a "$T"/state/runs/*.json)" 644
has "source git as lux, no privileges" "$(grep 'uid=1000' "$T/calls")" "--clear-groups --bounding-set=-all --inh-caps=-all --no-new-privs :: env -i"
has "source git only packs" "$(grep 'uid=1000' "$T/calls")" "pack-objects --revs --stdout"
has "eval as the eval user" "$(grep 'uid=990' "$T/calls")" "--no-update-lock-file"
hasnt "no --no-write-lock-file" "$(calls)" "--no-write-lock-file"
has "eval reads root's repo" "$(calls)" "git+file://$T/state/repo.git?ref=main&rev=$sha#"
has "eval has no ssh" "$(calls)" "GIT_SSH_COMMAND=false"
has "input URL rewritten to the mirror" "$(cat "$T/eval-gitconfig")" "[url \"file://$T/state/mirror/dispatcher.git\"]"
has "rewrite of the locked URL" "$(cat "$T/eval-gitconfig")" "insteadOf = $dep_url"
eq "mirror holds the locked rev" "$(git -C "$T/state/mirror/dispatcher.git" rev-parse refs/heads/main)" "$dep_rev"
eq "root repo holds the commit" "$(git -C "$T/state/repo.git" rev-parse refs/heads/main)" "$sha"
eq "check, then consume after the build" "$(grep -E '^(verifier|nix-build)' "$T/calls" | sed -E 's/.*--consume.*/consume/; s/^verifier.*/check/; s/^nix-build.*/build/' | tr '\n' ' ')" "check build consume "
hasnt "no notification on success" "$(calls)" notify
clean_state

reset "second run: records accumulate and are pruned"
for i in 1 2 3 4 5 6 7; do run run "$sha" "inv$i"; done
eq outcome "$(last .outcome)" deployed
eq "kept runs" "$(find "$T/state/runs" -name '*.json' | wc -l)" 5
eq history "$(wc -l <"$T/state/history.jsonl")" 7

reset "switch fails -> rollback"
echo 4 >"$T/flags/switch-new-rc"
echo canary-orphan.service >"$T/flags/switch-new-adds-failed"
run run "$sha"
eq exit "$rc" 1
eq outcome "$(last .outcome)" rolled_back
eq switch_exit "$(last .switch_exit)" 4
eq running "$(running)" "$PREV_SYS"
eq profile "$(profile)" "$PREV_SYS"
eq consumed "$(last .consumed)" true
eq "probes after" "$(last '.probes_after_rollback | map(.ok) | all')" true
eq "orphan failure reset" "$(cat "$T/failed")" ""
has notified "$(calls)" "notify start --no-block notify-telegram@nixos-approved-deploy@$sha.service"
clean_state

reset "probe fails -> rollback"
: >"$T/flags/probe-fail-$new_name"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
has reason "$(last .reason)" "probes failed: canary"
eq running "$(running)" "$PREV_SYS"
eq "probe detail" "$(last '.probes[0].detail')" "canary is dead"
clean_state

reset "rollback: previous switch exits non-zero but the system is back and healthy"
echo 4 >"$T/flags/switch-new-rc"
echo 4 >"$T/flags/switch-prev-rc"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back

reset "rollback probes fail -> rollback_failed"
: >"$T/flags/probe-fail-$new_name"
: >"$T/flags/probe-fail-$prev_name"
run run "$sha"
eq exit "$rc" 1
eq outcome "$(last .outcome)" rollback_failed
has notified "$(calls)" notify-telegram@
clean_state

reset "rollback cannot set the profile -> rollback_failed"
echo 1 >"$T/flags/switch-new-rc"
: >"$T/flags/nixenv-fail-prev"
run run "$sha"
eq outcome "$(last .outcome)" rollback_failed

for sig in TERM KILL; do
  reset "cut off mid-switch (SIG$sig) -> ExecStopPost rolls back"
  : >"$T/flags/switch-new-hang"
  script
  PATH="$T/bin:$PATH" INVOCATION_ID=cut setsid bash "$T/run.sh" run "$sha" >"$T/out" 2>&1 &
  for _ in $(seq 100); do [ -e "$T/hanging" ] && break; sleep 0.1; done
  eq "switching" "$(last .state)" switched-unverified
  sid=$(ps -o sid= -p "$(pgrep -f "$T/run.sh run" | head -1)" | tr -d ' ')
  pkill "-$sig" -s "$sid"
  wait
  eq "marker left" "$([ -e "$T/state/unverified.json" ] && echo yes || echo no)" yes
  eq "no result yet" "$(last .state)" switched-unverified

  # A start in the window before ExecStopPost must not touch anything.
  echo deactivating >"$T/flags/unit-state"
  run run "$sha_badrev" other
  eq "busy while the earlier run is alive" "$rc" 1
  has "busy" "$(cat "$T/out")" "result: busy"
  eq "marker kept" "$([ -e "$T/state/unverified.json" ] && echo yes || echo no)" yes
  eq "snapshot kept" "$([ -e "$T/state/snap/failed-before" ] && echo yes || echo no)" yes

  rm "$T/flags/switch-new-hang"
  run stop-post "$sha" cut
  eq "stop-post exit" "$rc" 0
  eq outcome "$(last .outcome)" rolled_back
  has reason "$(last .reason)" "cut off"
  eq running "$(running)" "$PREV_SYS"
  eq profile "$(profile)" "$PREV_SYS"
  clean_state
done

reset "stopped during the evaluation -> interrupted, nothing switched"
: >"$T/flags/eval-hang"
script
PATH="$T/bin:$PATH" INVOCATION_ID=stop setsid bash "$T/run.sh" run "$sha" >"$T/out" 2>&1 &
for _ in $(seq 100); do [ -e "$T/hanging" ] && break; sleep 0.1; done
pkill -TERM -s "$(ps -o sid= -p "$(pgrep -f "$T/run.sh run" | head -1)" | tr -d ' ')"
wait
eq outcome "$(last .outcome)" interrupted
unconsumed
untouched
clean_state

reset "unverified switch of a dead unit -> refused until the owner resolves it"
jq -n --arg s "$sha_badrev" '{invocation: "old", sha: $s, run: "/nonexistent", prev: "/x", out: "/y", unit: ("nixos-approved-deploy@" + $s + ".service")}' \
  >"$T/state/unverified.json"
run run "$sha"
eq outcome "$(last .outcome)" refused
has reason "$(last .reason)" "never verified"
eq "marker kept" "$([ -e "$T/state/unverified.json" ] && echo yes || echo no)" yes
eq "nothing ran" "$(calls)" ""

reset "lock held -> busy, last.json untouched"
echo '{"outcome":"keep"}' >"$T/state/last.json"
exec 8>"$T/state/lock"
flock -n 8
run run "$sha"
exec 8>&-
eq exit "$rc" 1
eq "last.json" "$(last .outcome)" keep
eq "run record" "$(jq -r .outcome "$T"/state/runs/*.json)" busy

reset "stop-post after a finished run changes nothing"
run run "$sha" done1
before=$(sha256sum "$T/state/last.json")
run stop-post "$sha" done1
eq exit "$rc" 0
eq "last.json" "$(sha256sum "$T/state/last.json")" "$before"
eq running "$(running)" "$NEW_SYS"

reset "stop-post: cut off before the switch -> interrupted"
jq -n --arg s "$sha" '{v: 1, invocation: "early", sha: $s, state: "running", steps: []}' \
  >"$T/state/runs/20260101T000000Z-${sha:0:12}.json"
run stop-post "$sha" early
eq outcome "$(last .outcome)" interrupted
untouched

# ---- the default probes of the built system -------------------------------------------------------

if [ -n "${PROBE_PACKAGE:-}" ]; then
  reset "default probes: healthy system with an old failure"
  probe_dir=$PROBE_PACKAGE
  echo old.service >"$T/failed"
  run run "$sha"
  eq outcome "$(last .outcome)" deployed
  eq "probe names" "$(last '.probes | map(.name) | sort | join(" ")')" \
    "caddy dispatcher-gateway network no-new-failed-units sshd system-running tailscaled"

  for bad_flag in inactive-sshd.service inactive-caddy.service inactive-tailscaled.service inactive-dispatcher-gateway.service; do
    reset "default probes: $bad_flag"
    probe_dir=$PROBE_PACKAGE
    # Inactive only under the new system: the rollback must pass.
    sed -i "/^ln -sfn/a : >\"\$T/flags/$bad_flag\"" "$NEW_SYS/bin/switch-to-configuration"
    sed -i "/^ln -sfn/a rm -f \"\$T/flags/$bad_flag\"" "$PREV_SYS/bin/switch-to-configuration"
    run run "$sha"
    eq outcome "$(last .outcome)" rolled_back
    has reason "$(last .reason)" "probes failed"
  done

  reset "default probes: gateway healthz 503"
  probe_dir=$PROBE_PACKAGE
  sed -i '/^ln -sfn/a printf 503 >"$T/flags/healthz"' "$NEW_SYS/bin/switch-to-configuration"
  sed -i '/^ln -sfn/a rm -f "$T/flags/healthz"' "$PREV_SYS/bin/switch-to-configuration"
  run run "$sha"
  eq outcome "$(last .outcome)" rolled_back
  has reason "$(last .reason)" "probes failed: dispatcher-gateway"

  reset "default probes: default route lost"
  probe_dir=$PROBE_PACKAGE
  sed -i '/^ln -sfn/a : >"$T/flags/no-route"' "$NEW_SYS/bin/switch-to-configuration"
  sed -i '/^ln -sfn/a rm -f "$T/flags/no-route"' "$PREV_SYS/bin/switch-to-configuration"
  run run "$sha"
  eq outcome "$(last .outcome)" rolled_back
  has reason "$(last .reason)" "probes failed: network"

  reset "default probes: a new failed unit"
  probe_dir=$PROBE_PACKAGE
  echo canary-orphan.service >"$T/flags/switch-new-adds-failed"
  run run "$sha"
  eq outcome "$(last .outcome)" rolled_back
  has reason "$(last .reason)" "no-new-failed-units, system-running"
fi

echo "passed $passes, failed $fails"
[ "$fails" = 0 ]
