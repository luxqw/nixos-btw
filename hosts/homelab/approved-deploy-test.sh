#!/usr/bin/env bash
# Dry run of approved-deploy.sh (the logic of nixos-approved-deploy@) as an ordinary user: real git,
# jq, flock and prlimit on scratch repositories and state; setpriv, nix, nix-env, nix-store, nvd,
# systemctl, the verifier, the probes, sshd and switch-to-configuration are stubs. Touches nothing
# outside a temp dir.
#
#   bash hosts/homelab/approved-deploy-test.sh
#
# PROBE_PACKAGE=<built config.approvedDeploy.probePackage> also runs the real default probes against
# the stubbed systemctl, ip, ss, sshd and curl (homelab's settings: LAN address 192.168.1.10).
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

# git as it is; notes the address space limit root's pack parser runs under.
real_git=$(command -v git)
stub git <<EOF
#!/usr/bin/env bash
case " \$* " in *" index-pack "*) echo "index-pack as=\$(ulimit -v) args: \$*" >>"\$T/calls" ;; esac
exec $real_git "\$@"
EOF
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
consume=0 commit="" target=""
while [ $# -gt 0 ]; do
  case $1 in
    --consume) consume=1 ;;
    --commit) commit=$2; shift ;;
    --require-target) target=$2; shift ;;
  esac
  shift
done
say() { printf '{\n "ok": %s,\n "reason": %s,\n "id": "ap-1",\n "consumed": %s\n}\n' "$1" "$2" "$3"; }
if [ -e "$T/flags/verifier-broken" ]; then echo "approved: cannot read" >&2; exit 2; fi
if [ -e "$T/flags/verifier-mute" ]; then exit 0; fi
if [ -z "$target" ]; then echo "approved: this stub requires --require-target" >&2; exit 2; fi
# The targets of the record's plan; by default the homelab unit of the checked commit.
targets=$(cat "$T/flags/record-targets" 2>/dev/null || echo "service:nixos-approved-deploy@$commit.service")
if ! grep -qxF -- "$target" <<<"$targets"; then say false '"target_mismatch"' false; exit 1; fi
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
if [ -e "$T/flags/nixenv-fail-new" ] && [ "$4" = "$NEW_SYS" ]; then exit 1; fi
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
case "$*" in
  "-4 route show default") [ -e "$T/flags/no-route4" ] || echo "default via 192.168.1.1 dev eth0" ;;
  "-6 route show default") [ ! -e "$T/flags/route6" ] || echo "default via fe80::1 dev eth0" ;;
  "-4 -o addr show")
    for a in $(cat "$T/flags/addrs" 2>/dev/null || echo 127.0.0.1 192.168.1.10 10.100.0.1); do
      echo "2: eth0    inet $a/24 brd 192.168.1.255 scope global eth0"
    done
    ;;
  *) echo "unexpected ip $*" >&2; exit 99 ;;
esac
EOF
stub ss <<'EOF'
#!/usr/bin/env bash
[ "$*" = "-Hltn sport = :22" ] || { echo "unexpected ss $*" >&2; exit 99; }
if [ -e "$T/flags/listen" ]; then
  for a in $(cat "$T/flags/listen"); do echo "LISTEN 0      128    $a    0.0.0.0:*"; done
else
  printf 'LISTEN 0      128    0.0.0.0:22    0.0.0.0:*\nLISTEN 0      128    [::]:22    [::]:*\n'
fi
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
[ "$SYSTEM" = "$cur" ] || { echo "probing $SYSTEM while $cur runs"; exit 1; }
if [ -e "$T/flags/probe-fail-$(basename "$cur")" ]; then echo "canary is dead"; exit 1; fi
EOF
chmod +x "$T/probes/canary"
# A probe that never answers under the new system, and one after it.
mkdir -p "$T/probes-hang"
cat >"$T/probes-hang/a-hang" <<'EOF'
#!/usr/bin/env bash
if [ "$(readlink -f "$T/current")" = "$NEW_SYS" ]; then sleep 60; fi
EOF
cp "$T/probes/canary" "$T/probes-hang/b-canary"
chmod +x "$T/probes-hang/a-hang" "$T/probes-hang/b-canary"
# Under the new system: the first round fails fast, every later one hangs.
mkdir -p "$T/probes-late-hang"
cat >"$T/probes-late-hang/a-hang-later" <<'EOF'
#!/usr/bin/env bash
if [ "$(readlink -f "$T/current")" = "$NEW_SYS" ]; then
  if [ -e "$T/flags/asked" ]; then sleep 60; fi
  : >"$T/flags/asked"
fi
EOF
cp "$T/probes/canary" "$T/probes-late-hang/b-canary"
chmod +x "$T/probes-late-hang/a-hang-later" "$T/probes-late-hang/b-canary"

# ---- fixture -------------------------------------------------------------------------------------

new_name="$(printf 'c%.0s' {1..32})-nixos-system-homelab-new"
prev_name="$(printf 'd%.0s' {1..32})-nixos-system-homelab-prev"
export T NEW_SYS="$T/store/$new_name" PREV_SYS="$T/store/$prev_name"
# The script runs some commands under `env -i`, so the stubs carry these themselves.
sed -i "1a export T=$T NEW_SYS=$NEW_SYS PREV_SYS=$PREV_SYS" "$T"/bin/*

mk_system() { # <path> <kind new|prev>
  mkdir -p "$1/bin" "$1/etc/systemd/system"
  : >"$1/etc/systemd/system/nixos-approved-deploy@.service"
  printf '[Service]\nExecStart=%s -D -f /etc/ssh/sshd_config\n' "$1/bin/sshd" >"$1/etc/systemd/system/sshd.service"
  cat >"$1/bin/sshd" <<EOF
#!/usr/bin/env bash
echo "sshd $2 \$*" >>"\$T/calls"
[ ! -e "\$T/flags/sshd-bad-$2" ]
EOF
  # test: activate (the running system changes). boot: the boot loader's default.
  cat >"$1/bin/switch-to-configuration" <<EOF
#!/usr/bin/env bash
echo "switch $2 \$*" >>"\$T/calls"
[ -e /proc/self/fd/9 ] && echo "LEAK fd9 switch" >>"\$T/calls"
case \$1 in
  test)
    ln -sfn "$1" "\$T/current"
    if [ -f "\$T/hooks/$2" ]; then . "\$T/hooks/$2"; fi
    if [ -e "\$T/flags/switch-$2-hang" ]; then : >"\$T/hanging"; sleep 60; fi
    if [ -e "\$T/flags/switch-$2-adds-failed" ]; then cat "\$T/flags/switch-$2-adds-failed" >>"\$T/failed"; fi
    exit "\$(cat "\$T/flags/switch-$2-rc" 2>/dev/null || echo 0)"
    ;;
  boot)
    if [ -e "\$T/flags/boot-$2-hang" ]; then : >"\$T/hanging"; sleep 60; fi
    rc="\$(cat "\$T/flags/boot-$2-rc" 2>/dev/null || echo 0)"
    [ "\$rc" != 0 ] || ln -sfn "$1" "\$T/bootdefault"
    exit "\$rc"
    ;;
  *) exit 99 ;;
esac
EOF
  chmod +x "$1/bin/switch-to-configuration" "$1/bin/sshd"
}

# hook <new|prev> <shell line>: run when that system is activated.
hook() { echo "$2" >>"$T/hooks/$1"; }

reset() {
  current_case=$1
  rm -rf "$T/state" "$T/flags" "$T/hooks" "$T/calls" "$T/failed" "$T/store" "$T/out" "$T/hanging" "$T/current" \
    "$T/profile" "$T/bootdefault"
  mkdir -p "$T/state/runs" "$T/flags" "$T/hooks" "$T/store"
  : >"$T/calls"
  : >"$T/failed"
  echo "ssh-ed25519 AAAA lux" >"$T/authorized_keys"
  : >"$T/store/$(printf 'a%.0s' {1..32})-nixos-system-homelab-1.drv"
  mk_system "$NEW_SYS" new
  mk_system "$PREV_SYS" prev
  ln -s "$PREV_SYS" "$T/current"
  ln -s "$PREV_SYS" "$T/profile"
  ln -s "$PREV_SYS" "$T/bootdefault"
  probe_dir=$T/probes
  run_timeout=3600
  probe_timeout=2
  max_pack=100000000
  import_mem=1073741824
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
PROBE_DIR=$probe_dir EMPTY_NIX_CONF=/dev/null AUTHORIZED_KEYS=$T/authorized_keys SSHD_CONFIG=$T/sshd_config
RUN_TIMEOUT=$run_timeout CHECK_TIMEOUT=20 IMPORT_TIMEOUT=60 EVAL_TIMEOUT=60 BUILD_TIMEOUT=60
SWITCH_TIMEOUT=100 BOOT_TIMEOUT=50 PROBE_TIMEOUT=$probe_timeout PROBE_CMD_TIMEOUT=10 PROBE_INTERVAL=1 SETTLE=0 LOCK_WAIT=5
MAX_PACK_BYTES=$max_pack IMPORT_MEM_BYTES=$import_mem KEEP_RUNS=5
EOF
    cat "$here/approved-deploy.sh"
  } >"$T/run.sh"
}

run() { # <run|stop-post|boot-check> <instance> [invocation]; sets rc
  script
  rc=0
  PATH="$T/bin:$PATH" INVOCATION_ID=${3:-inv1} bash "$T/run.sh" "$1" "$2" >"$T/out" 2>&1 || rc=$?
}

# cut <signal>: start a run of $sha, wait until a stub hangs, kill the whole session.
start_hanging() {
  script
  PATH="$T/bin:$PATH" INVOCATION_ID=cut setsid bash "$T/run.sh" run "$sha" >"$T/out" 2>&1 &
  for _ in $(seq 100); do [ -e "$T/hanging" ] && break; sleep 0.1; done
}
kill_hanging() {
  local sid
  sid=$(ps -o sid= -p "$(pgrep -f "$T/run.sh run" | head -1)" | tr -d ' ')
  pkill "-$1" -s "$sid"
  wait
}

last() { jq -r "$1" "$T/state/last.json" 2>/dev/null; }
hist() { tail -n 1 "$T/state/history.jsonl" 2>/dev/null | jq -r "$1"; }
keep_last() { echo '{"outcome":"keep"}' >"$T/state/last.json"; }
calls() { cat "$T/calls"; }
count() { grep -cF -- "$1" "$T/calls"; }
running() { readlink -f "$T/current"; }
profile() { readlink -f "$T/profile"; }
bootdefault() { readlink -f "$T/bootdefault"; }
marker() { [ -e "$T/state/unverified.json" ] && echo yes || echo no; }
# The switching, profile and verifier calls of a run, in order.
sequence() {
  grep -E '^(verifier|nix-build|switch|nix-env)' "$T/calls" |
    sed -E "s/^verifier.*--consume.*/consume/; s/^verifier.*/check/; s/^nix-build.*/build/; s/^nix-env .*$new_name/profile-new/; s/^nix-env .*$prev_name/profile-prev/; s/^switch (new|prev) /\1-/" |
    tr '\n' ' '
}
untouched() {
  eq "nothing switched" "$(running)" "$PREV_SYS"
  eq "profile unchanged" "$(profile)" "$PREV_SYS"
  hasnt "no switch" "$(calls)" "switch new"
}
on_previous() {
  eq running "$(running)" "$PREV_SYS"
  eq profile "$(profile)" "$PREV_SYS"
  eq "boot default" "$(bootdefault)" "$PREV_SYS"
}
unconsumed() { hasnt "approval not consumed" "$(calls)" "--consume"; }
clean_state() {
  eq "no marker" "$(marker)" no
  eq "no work dirs" "$(find "$T/state" -maxdepth 1 \( -name 'work.*' -o -name snap -o -name pending -o -name prev-root \) | wc -l)" 0
  hasnt "lock descriptor not inherited" "$(calls)" LEAK
}
# A run refused at the gate: in runs/ and history.jsonl, never last.json, nothing imported.
refused_at_gate() { # <reason fragment>
  eq exit "$rc" 1
  eq "last.json untouched" "$(last .outcome)" keep
  eq outcome "$(hist .outcome)" refused
  eq "gate not passed" "$(hist .gate_passed)" false
  has reason "$(hist .reason)" "$1"
  eq "run record" "$(jq -r .outcome "$T"/state/runs/*.json)" refused
  hasnt "no import before approval" "$(calls)" setpriv
  eq "no root repository" "$([ -e "$T/state/repo.git" ] && echo yes || echo no)" no
  hasnt "no build" "$(calls)" nix-build
  unconsumed
  untouched
  clean_state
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
  keep_last
  echo "$reason" >"$T/flags/check-refused"
  run run "$sha"
  refused_at_gate "$reason"
done

reset "record without the homelab target (a legion-only plan)"
keep_last
echo "host:legion" >"$T/flags/record-targets"
run run "$sha"
refused_at_gate target_mismatch

reset "record targets another commit's unit"
keep_last
echo "service:nixos-approved-deploy@$sha_badrev.service" >"$T/flags/record-targets"
run run "$sha"
refused_at_gate target_mismatch

reset "verifier broken (exit 2)"
keep_last
: >"$T/flags/verifier-broken"
run run "$sha"
refused_at_gate "exit 2"

reset "verifier exits 0 without a verdict"
keep_last
: >"$T/flags/verifier-mute"
run run "$sha"
refused_at_gate "without an ok verdict"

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

reset "pack over the input bound"
max_pack=10
run run "$sha"
eq outcome "$(last .outcome)" import-failed
unconsumed
untouched

reset "pack parser out of memory"
import_mem=3000000
run run "$sha"
eq outcome "$(last .outcome)" import-failed
unconsumed
untouched
clean_state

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
eq "gate passed" "$(last .gate_passed)" true
eq sha "$(last .sha)" "$sha"
eq out "$(last .out)" "$NEW_SYS"
eq prev "$(last .prev)" "$PREV_SYS"
eq consumed "$(last .consumed)" true
eq record "$(last .record_id)" ap-1
eq running "$(running)" "$NEW_SYS"
eq profile "$(profile)" "$NEW_SYS"
eq "boot default" "$(bootdefault)" "$NEW_SYS"
eq "boot exit" "$(last .boot_exit)" 0
eq "no rollback" "$(last '.rollback_exits | length')" 0
has diff "$(last .closure_diff)" "1 entries changed; Closure size"
eq probes "$(last '.probes | map(.ok) | all')" true
eq "input recorded" "$(last '.inputs[0].rev')" "$dep_rev"
eq "history lines" "$(wc -l <"$T/state/history.jsonl")" 1
eq "last.json readable" "$(stat -c %a "$T/state/last.json")" 644
eq "run record readable" "$(stat -c %a "$T"/state/runs/*.json)" 644
eq "history readable" "$(stat -c %a "$T/state/history.jsonl")" 644
eq "history lock is root's alone" "$(stat -c %a "$T/state/history.lock")" 600
eq "both verifier calls require the homelab target" \
  "$(grep '^verifier' "$T/calls" | grep -cF -- "--require-target service:nixos-approved-deploy@$sha.service ")" 2
eq "verifier calls" "$(grep -c '^verifier' "$T/calls")" 2
has "source git as lux, no privileges" "$(grep 'uid=1000' "$T/calls")" "--clear-groups --bounding-set=-all --inh-caps=-all --no-new-privs :: env -i"
has "source git only packs" "$(grep 'uid=1000' "$T/calls")" "pack-objects --revs --stdout"
has "pack parser capped at 1 GiB" "$(grep '^index-pack' "$T/calls")" "index-pack as=1048576 "
has "pack parser single-threaded" "$(grep '^index-pack' "$T/calls")" "--strict --threads=1 --max-input-size="
has "eval as the eval user" "$(grep 'uid=990' "$T/calls")" "--no-update-lock-file"
hasnt "no --no-write-lock-file" "$(calls)" "--no-write-lock-file"
has "eval reads root's repo" "$(calls)" "git+file://$T/state/repo.git?ref=main&rev=$sha#"
has "eval has no ssh" "$(calls)" "GIT_SSH_COMMAND=false"
has "input URL rewritten to the mirror" "$(cat "$T/eval-gitconfig")" "[url \"file://$T/state/mirror/dispatcher.git\"]"
has "rewrite of the locked URL" "$(cat "$T/eval-gitconfig")" "insteadOf = $dep_url"
eq "mirror holds the locked rev" "$(git -C "$T/state/mirror/dispatcher.git" rev-parse refs/heads/main)" "$dep_rev"
eq "root repo holds the commit" "$(git -C "$T/state/repo.git" rev-parse refs/heads/main)" "$sha"
eq "consume after the build, profile and boot default after the probes" "$(sequence)" \
  "check build consume new-test profile-new new-boot "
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
on_previous
eq consumed "$(last .consumed)" true
eq "probes after" "$(last '.probes_after_rollback | map(.ok) | all')" true
eq "orphan failure reset" "$(cat "$T/failed")" ""
eq "profile and boot loader never touched" "$(sequence)" "check build consume new-test prev-test "
has notified "$(calls)" "notify start --no-block notify-telegram@nixos-approved-deploy@$sha.service"
clean_state

reset "probe fails -> rollback"
: >"$T/flags/probe-fail-$new_name"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
has reason "$(last .reason)" "probes failed: canary"
on_previous
eq "probe detail" "$(last '.probes[0].detail')" "canary is dead"
eq "profile and boot loader never touched" "$(sequence)" "check build consume new-test prev-test "
clean_state

reset "rollback: previous switch exits non-zero -> retried once, system back and healthy"
echo 4 >"$T/flags/switch-new-rc"
echo 4 >"$T/flags/switch-prev-rc"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
eq "one retry" "$(count 'switch prev test')" 2
eq "exits recorded" "$(last '.rollback_exits | join(",")')" "4,4"

reset "rollback: probes fail, pass after the retry -> rolled_back"
: >"$T/flags/probe-fail-$new_name"
: >"$T/flags/probe-fail-$prev_name"
hook prev "[ \"\$(grep -c 'switch prev test' \"$T/calls\")\" -lt 2 ] || rm -f \"$T/flags/probe-fail-$prev_name\""
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
eq "one retry" "$(count 'switch prev test')" 2
clean_state

reset "rollback probes fail -> rollback_failed after one retry"
: >"$T/flags/probe-fail-$new_name"
: >"$T/flags/probe-fail-$prev_name"
run run "$sha"
eq exit "$rc" 1
eq outcome "$(last .outcome)" rollback_failed
eq "one retry, no more" "$(count 'switch prev test')" 2
has notified "$(calls)" notify-telegram@
clean_state

reset "the boot loader refuses the new system -> rolled back"
echo 1 >"$T/flags/boot-new-rc"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
has reason "$(last .reason)" "boot default failed"
eq "boot exit" "$(last .boot_exit)" 1
on_previous
eq sequence "$(sequence)" "check build consume new-test profile-new new-boot prev-test profile-prev prev-boot "
has notified "$(calls)" notify-telegram@
clean_state

reset "the new profile cannot be set -> rolled back"
: >"$T/flags/nixenv-fail-new"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
on_previous
hasnt "new never the boot default" "$(calls)" "switch new boot"
clean_state

reset "the boot loader refuses both systems -> rollback_failed"
echo 1 >"$T/flags/boot-new-rc"
echo 1 >"$T/flags/boot-prev-rc"
run run "$sha"
eq outcome "$(last .outcome)" rollback_failed
has reason "$(last .reason)" "boot default exit 1"

reset "rollback cannot set the profile -> rollback_failed"
echo 1 >"$T/flags/boot-new-rc"
: >"$T/flags/nixenv-fail-prev"
run run "$sha"
eq outcome "$(last .outcome)" rollback_failed
eq profile "$(profile)" "$NEW_SYS"

reset "the profile was not on the running system before -> rollback puts both on it"
mkdir -p "$T/store/other"
ln -sfn "$T/store/other" "$T/profile"
: >"$T/flags/probe-fail-$new_name"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
on_previous
eq sequence "$(sequence)" "check build consume new-test prev-test profile-prev prev-boot "

reset "a hung probe does not outlast the probe window"
probe_dir=$T/probes-hang
began=$SECONDS
run run "$sha"
took=$((SECONDS - began))
eq outcome "$(last .outcome)" rolled_back
has reason "$(last .reason)" "probes failed: a-hang"
eq "the probe after it is cut" "$(last '.probes[1].detail')" "not run: the probe window is over"
if [ "$took" -lt 30 ]; then ok; else bad "took $took s, the hung probe ran its own timeout or longer"; fi
clean_state

reset "a later round cut off by the window reports the last whole one"
probe_dir=$T/probes-late-hang
probe_timeout=8
: >"$T/flags/probe-fail-$new_name"
run run "$sha"
eq outcome "$(last .outcome)" rolled_back
has reason "$(last .reason)" "probes failed: b-canary"
eq detail "$(last '.probes[1].detail')" "canary is dead"

for sig in TERM KILL; do
  reset "cut off mid-switch (SIG$sig) -> ExecStopPost rolls back"
  : >"$T/flags/switch-new-hang"
  start_hanging
  eq "switching" "$(last .state)" switched-unverified
  kill_hanging "$sig"
  eq "marker left" "$(marker)" yes
  eq "no result yet" "$(last .state)" switched-unverified
  eq "a reboot now boots the previous system" "$(profile) $(bootdefault)" "$PREV_SYS $PREV_SYS"

  # A start in the window before ExecStopPost must not touch anything.
  echo deactivating >"$T/flags/unit-state"
  run run "$sha_badrev" other
  eq "busy while the earlier run is alive" "$rc" 1
  has "busy" "$(cat "$T/out")" "result: busy"
  eq "busy in history" "$(hist .outcome)" busy
  eq "last.json is still the cut run" "$(last .state)" switched-unverified
  eq "marker kept" "$(marker)" yes
  eq "snapshot kept" "$([ -e "$T/state/snap/failed-before" ] && echo yes || echo no)" yes

  rm "$T/flags/switch-new-hang"
  run stop-post "$sha" cut
  eq "stop-post exit" "$rc" 0
  eq outcome "$(last .outcome)" rolled_back
  has reason "$(last .reason)" "cut off"
  on_previous
  hasnt "boot loader never touched" "$(calls)" " boot"
  clean_state

  reset "cut off while making the new system the default (SIG$sig) -> both put back"
  : >"$T/flags/boot-new-hang"
  start_hanging
  eq "committing" "$(jq -r .committing "$T/state/unverified.json")" true
  kill_hanging "$sig"
  eq "profile already moved" "$(profile)" "$NEW_SYS"
  rm "$T/flags/boot-new-hang"
  run stop-post "$sha" cut
  eq outcome "$(last .outcome)" rolled_back
  on_previous
  has "boot default restored" "$(calls)" "switch prev boot"
  clean_state
done

reset "boot check: nothing unverified"
run boot-check ""
eq exit "$rc" 0
eq "nothing ran" "$(calls)" ""

stale_marker() {
  jq -n --arg s "$sha_badrev" '{invocation: "old", sha: $s, run: "/nonexistent", prev: "/x", out: "/y", unit: ("nixos-approved-deploy@" + $s + ".service")}' \
    >"$T/state/unverified.json"
}

reset "boot check: unverified switch -> notified, nothing else"
stale_marker
run boot-check ""
eq exit "$rc" 0
has logged "$(cat "$T/out")" "UNVERIFIED SWITCH"
eq "only the notification" "$(calls)" "notify start --no-block notify-telegram@nixos-approved-deploy@$sha_badrev.service"
eq "marker kept" "$(marker)" yes
untouched

reset "boot check: the marker's unit is running -> quiet"
stale_marker
echo activating >"$T/flags/unit-state"
run boot-check ""
eq exit "$rc" 0
eq "nothing ran" "$(calls)" ""

reset "boot check: unreadable marker -> notified"
: >"$T/state/unverified.json"
run boot-check ""
eq exit "$rc" 0
has notified "$(calls)" "notify-telegram@nixos-approved-deploy@.service"
eq "marker kept" "$(marker)" yes

reset "stopped during the evaluation -> interrupted, nothing switched"
: >"$T/flags/eval-hang"
start_hanging
kill_hanging TERM
eq outcome "$(last .outcome)" interrupted
unconsumed
untouched
clean_state

reset "unverified switch of a dead unit -> refused until the owner resolves it"
keep_last
stale_marker
run run "$sha"
eq exit "$rc" 1
eq "last.json untouched" "$(last .outcome)" keep
eq outcome "$(hist .outcome)" refused
has reason "$(hist .reason)" "never verified"
eq "marker kept" "$(marker)" yes
eq "nothing ran" "$(calls)" ""

reset "lock held -> busy, last.json untouched"
keep_last
exec 8>"$T/state/lock"
flock -n 8
run run "$sha"
exec 8>&-
eq exit "$rc" 1
eq "last.json" "$(last .outcome)" keep
eq "run record" "$(jq -r .outcome "$T"/state/runs/*.json)" busy
eq "history" "$(hist .outcome)" busy

reset "a refused retry keeps the deployed result"
run run "$sha" first
echo consumed >"$T/flags/check-refused"
run run "$sha" retry
eq "last.json" "$(last .outcome)" deployed
eq "history" "$(jq -r .outcome "$T/state/history.jsonl" | tr '\n' ' ')" "deployed refused "

reset "stop-post after a finished run changes nothing"
run run "$sha" done1
before=$(sha256sum "$T/state/last.json")
run stop-post "$sha" done1
eq exit "$rc" 0
eq "last.json" "$(sha256sum "$T/state/last.json")" "$before"
eq running "$(running)" "$NEW_SYS"

early_record() { # <gate passed>
  jq -n --arg s "$sha" --argjson g "$1" '{v: 1, invocation: "early", sha: $s, state: "running", gate_passed: $g, steps: []}' \
    >"$T/state/runs/20260101T000000Z-${sha:0:12}.json"
}

reset "stop-post: cut off before the switch -> interrupted"
early_record true
run stop-post "$sha" early
eq outcome "$(last .outcome)" interrupted
untouched

reset "stop-post: cut off before the gate -> history only"
keep_last
early_record false
run stop-post "$sha" early
eq "last.json" "$(last .outcome)" keep
eq "history" "$(hist .outcome)" interrupted

# ---- the default probes of the built system -------------------------------------------------------

if [ -n "${PROBE_PACKAGE:-}" ]; then
  probes_reset() {
    reset "default probes: $1"
    probe_dir=$PROBE_PACKAGE
    # A healthy round returns at once, so a wide window costs nothing and survives a loaded machine.
    probe_timeout=60
  }
  # rolls_back <probe names> <detail fragment>
  rolls_back() {
    # Here the new system uses up the whole window.
    probe_timeout=10
    run run "$sha"
    eq outcome "$(last .outcome)" rolled_back
    has reason "$(last .reason)" "probes failed: $1"
    has detail "$(last '.probes | map(select(.ok | not) | .detail) | join("; ")')" "$2"
    eq "healthy again on the previous system" "$(last '.probes_after_rollback | map(.ok) | all')" true
  }

  probes_reset "healthy system with an old failure"
  echo old.service >"$T/failed"
  run run "$sha"
  eq outcome "$(last .outcome)" deployed
  eq "probe names" "$(last '.probes | map(.name) | sort | join(" ")')" \
    "caddy dispatcher-gateway network no-new-failed-units sshd system-running tailscaled"
  has "the new system's sshd checks the config" "$(calls)" "sshd new -t -f $T/sshd_config"

  for unit in sshd caddy tailscaled dispatcher-gateway; do
    probes_reset "$unit inactive"
    # Inactive only under the new system: the rollback must pass.
    hook new ": >\"$T/flags/inactive-$unit.service\""
    hook prev "rm -f \"$T/flags/inactive-$unit.service\""
    rolls_back "$unit" "$unit.service is not active"
  done

  probes_reset "gateway healthz 503"
  hook new "printf 503 >\"$T/flags/healthz\""
  hook prev "rm -f \"$T/flags/healthz\""
  rolls_back dispatcher-gateway "answered 503"

  for listener in 192.168.1.10:22 "[::]:22" "*:22"; do
    probes_reset "ssh listens on $listener only"
    hook new "echo '$listener' >\"$T/flags/listen\""
    run run "$sha"
    eq outcome "$(last .outcome)" deployed
  done

  for listener in 127.0.0.1:22 10.100.0.1:22 192.168.1.10:2222 ""; do
    probes_reset "ssh listens on '$listener' only"
    hook new "echo '$listener' >\"$T/flags/listen\""
    hook prev "rm -f \"$T/flags/listen\""
    rolls_back sshd "no listener on port 22"
  done

  probes_reset "the new sshd rejects the config"
  : >"$T/flags/sshd-bad-new"
  rolls_back sshd "sshd -t fails"

  probes_reset "lux's authorized keys emptied"
  hook new ": >\"$T/authorized_keys\""
  hook prev "echo 'ssh-ed25519 AAAA lux' >\"$T/authorized_keys\""
  rolls_back sshd "missing or empty"

  probes_reset "lux's authorized keys changed"
  hook new "echo 'ssh-ed25519 BBBB other' >\"$T/authorized_keys\""
  hook prev "echo 'ssh-ed25519 AAAA lux' >\"$T/authorized_keys\""
  rolls_back sshd "changed"

  probes_reset "an IPv4 address gone"
  hook new "echo 127.0.0.1 10.100.0.1 192.168.1.11 >\"$T/flags/addrs\""
  hook prev "rm -f \"$T/flags/addrs\""
  rolls_back network "IPv4 addresses gone: 192.168.1.10"

  probes_reset "an added IPv4 address"
  hook new "echo 127.0.0.1 192.168.1.10 10.100.0.1 10.9.9.9 >\"$T/flags/addrs\""
  run run "$sha"
  eq outcome "$(last .outcome)" deployed

  probes_reset "IPv4 default route lost, IPv6 keeps one"
  : >"$T/flags/route6"
  hook new ": >\"$T/flags/no-route4\""
  hook prev "rm -f \"$T/flags/no-route4\""
  rolls_back network "IPv4 default route is gone"

  probes_reset "IPv6-only default route lost"
  : >"$T/flags/no-route4"
  : >"$T/flags/route6"
  hook new "rm -f \"$T/flags/route6\""
  hook prev ": >\"$T/flags/route6\""
  rolls_back network "IPv6 default route is gone"

  probes_reset "a new failed unit"
  echo canary-orphan.service >"$T/flags/switch-new-adds-failed"
  rolls_back "no-new-failed-units, system-running" "new failed units: canary-orphan.service"
fi

echo "passed $passes, failed $fails"
[ "$fails" = 0 ]
