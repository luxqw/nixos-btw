# shellcheck shell=bash
# Logic of nixos-approved-deploy@<sha>.service (hosts/homelab/approved-deploy.nix; trust model there).
# Not run on its own: approved-deploy.nix prepends the settings below (no environment overrides in the
# production script), approved-deploy-test.sh prepends its own with stubbed commands.
#
# Steps are numbered as in the 4.4 design (1 instance, 2 gate, 3 import, 4 local inputs, 6 evaluation,
# 7 build, 8 consume, 9 switch, 10 probes, 11 rollback, 12 success). Step 5 (a source export) is not
# needed: the evaluation reads root's repository with git+file. The switch of step 9 only activates
# (switch-to-configuration test): the profile and the boot default move in step 12, after the probes.
#
# Settings (shell variables): STATE PROFILE CURRENT_SYSTEM STORE_DIR VERIFIER REPO_NAME REPO_PATH
# SOURCE_USER EVAL_USER ATTR HOST_NAME UNIT_PREFIX NOTIFY_TEMPLATE LOCAL_INPUTS HOMELAB_HOSTS
# PROBE_DIR EMPTY_NIX_CONF AUTHORIZED_KEYS SSHD_CONFIG RUN_TIMEOUT CHECK_TIMEOUT IMPORT_TIMEOUT
# EVAL_TIMEOUT BUILD_TIMEOUT SWITCH_TIMEOUT BOOT_TIMEOUT PROBE_TIMEOUT PROBE_CMD_TIMEOUT
# PROBE_INTERVAL SETTLE LOCK_WAIT MAX_PACK_BYTES IMPORT_MEM_BYTES KEEP_RUNS
#
# Usage: <script> run <instance> | <script> stop-post <instance> | <script> boot-check

log() { echo "$UNIT_PREFIX: $*"; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

# Text that came out of an unprivileged process: one line, printable, bounded, so it cannot pose as
# further lines of this unit's journal.
clean() {
  local t
  t=$(tail -c "${1:-600}" | tr -c '[:print:]' ' ' | tr -s ' ')
  printf '%s' "${t% }"
}

# ---- run record ---------------------------------------------------------------------------------

# rec <jq filter> [jq args...]: rewrite the run record of this run.
rec() {
  local filter=$1
  shift
  jq "$@" "$filter" "$run_file" >"$run_file.new"
  chmod 0644 "$run_file.new"
  mv "$run_file.new" "$run_file"
}

rec_str() { rec '.[$k] = $v' --arg k "$1" --arg v "$2"; }

step() {
  local name=$1 detail=${2:-}
  log "$name${detail:+: $detail}"
  rec '.steps += [{at: $at, step: $s, detail: $d}]' --arg at "$(now)" --arg s "$name" --arg d "$detail"
}

write_last() {
  cp "$run_file" "$STATE/last.json.new"
  chmod 0644 "$STATE/last.json.new"
  mv "$STATE/last.json.new" "$STATE/last.json"
}

# One line of history.jsonl. Refused and busy runs get here without the run lock, so the file has its
# own, which only root can open.
history_add() {
  (
    umask 077
    exec 7>>"$STATE/history.lock"
    umask 022
    flock -w 30 7 || log "the history lock is held; writing anyway"
    jq -c . "$run_file" >>"$STATE/history.jsonl"
    tail -n 100 "$STATE/history.jsonl" >"$STATE/history.jsonl.new"
    chmod 0644 "$STATE/history.jsonl.new"
    mv "$STATE/history.jsonl.new" "$STATE/history.jsonl"
  )
}

# publish: the finished run record goes to history.jsonl. Only a run that passed the gate also becomes
# last.json: lux can start any instance, and a refused start must not replace a real run's result.
publish() {
  if [ "$(jq -r .gate_passed "$run_file")" = true ]; then write_last; fi
  history_add
}

# finish <outcome> <reason>: final state of the run.
finish() {
  outcome=$1
  rec '.state = $o | .outcome = $o | .reason = $r | .ended = $e' --arg o "$1" --arg r "$2" --arg e "$(now)"
  publish
  log "result: $1 ($2)"
}

die() {
  finish "$1" "$2"
  exit 1
}

new_run_file() {
  local base n=0
  base="$STATE/runs/$(date -u +%Y%m%dT%H%M%SZ)-${sha:0:12}"
  run_file="$base.json"
  while [ -e "$run_file" ]; do
    n=$((n + 1))
    run_file="$base-$n.json"
  done
  jq -n --arg sha "$sha" --arg inv "${INVOCATION_ID:-}" --arg start "$(now)" \
    '{v: 1, invocation: $inv, sha: $sha, started: $start, ended: null, state: "running", outcome: null, reason: null,
      record_id: null, gate_passed: false, consumed: false, inputs: [], evaluated_by: null, drv: null, out: null,
      prev: null, closure_diff: null, switch_exit: null, boot_exit: null, rollback_exits: [], probes: [],
      probes_after_rollback: [], steps: []}' >"$run_file"
  chmod 0644 "$run_file"
}

prune_runs() {
  find "$STATE/runs" -maxdepth 1 -type f -name '*.json' -printf '%f\n' | sort -r | tail -n +"$((KEEP_RUNS + 1))" |
    while read -r f; do rm -f "$STATE/runs/$f"; done
}

notify_failure() {
  [ -n "$NOTIFY_TEMPLATE" ] || return 0
  timeout 30 systemctl start --no-block "$NOTIFY_TEMPLATE$UNIT_PREFIX@$sha.service" ||
    log "could not start the failure notification"
}

# ---- git: never root git on data the source user owns --------------------------------------------

# Root's git: only on root's own repositories, with no system or global configuration.
root_git() {
  env -i "PATH=$PATH" HOME=/var/empty GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 \
    GIT_TERMINAL_PROMPT=0 git -c core.hooksPath=/dev/null -c protocol.ext.allow=never "$@"
}

# drop_to <user> <command...>: no capabilities, no supplementary groups, no new privileges, no lock
# descriptor.
drop_to() {
  local user=$1 uid gid
  shift
  uid=$(id -u "$user") || return 1
  gid=$(id -g "$user") || return 1
  setpriv --reuid "$uid" --regid "$gid" --clear-groups --bounding-set=-all --inh-caps=-all --no-new-privs \
    "$@" 9>&-
}

# The source user's git: only writes a pack to stdout. Its stderr goes to a file, not the journal.
source_pack() {
  drop_to "$SOURCE_USER" env -i "PATH=$PATH" HOME=/var/empty GIT_CONFIG_NOSYSTEM=1 \
    GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 \
    timeout "$IMPORT_TIMEOUT" git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c core.untrackedCache=false -c core.pager=cat \
    -c protocol.ext.allow=never -C "$1" pack-objects --revs --stdout -q
}

# import_commit <source bare repo> <sha> <root repo> <branch>
# The source user streams a pack of <sha> and its history; root only parses that stream into a fresh
# repository of its own. Objects are content-addressed: a lying source can only make this fail. The
# parser's address space is capped (a small delta can claim a huge result).
import_commit() {
  local src=$1 rev=$2 dest=$3 branch=$4
  if [ ! -d "$dest" ]; then
    root_git init --quiet --bare "$dest" || return 1
  fi
  : >"$work/import.err"
  printf '%s\n' "$rev" |
    source_pack "$src" 2>>"$work/import.err" |
    timeout "$IMPORT_TIMEOUT" prlimit --as="$IMPORT_MEM_BYTES" \
      env -i "PATH=$PATH" HOME=/var/empty GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
      git -C "$dest" index-pack --stdin --strict --threads=1 --max-input-size="$MAX_PACK_BYTES" \
      >/dev/null 2>>"$work/import.err" 9>&- ||
    return 1
  [ "$(root_git -C "$dest" cat-file -t "$rev" 2>>"$work/import.err")" = commit ] || return 1
  root_git -C "$dest" rev-list --objects --missing=error "$rev" >/dev/null 2>>"$work/import.err" || return 1
  root_git -C "$dest" rev-list --objects --missing=error "$rev^{tree}" >/dev/null 2>>"$work/import.err" || return 1
  root_git -C "$dest" update-ref "refs/heads/$branch" "$rev" || return 1
  root_git -C "$dest" symbolic-ref HEAD "refs/heads/$branch" || return 1
}

# ---- probes --------------------------------------------------------------------------------------

failed_units() { systemctl list-units --state=failed --plain --no-legend --no-pager | awk 'NF {print $1}' | sort -u; }
default_route4() { ip -4 route show default | grep -c . || true; }
default_route6() { ip -6 route show default | grep -c . || true; }
ipv4_addresses() { ip -4 -o addr show | awk '{sub(/\/.*/, "", $4); print $4}' | sort -u; }

snapshot() {
  rm -rf "${STATE:?}/snap"
  mkdir -m 0755 "$STATE/snap"
  failed_units >"$STATE/snap/failed-before"
  { systemctl is-system-running || true; } >"$STATE/snap/state-before"
  default_route4 >"$STATE/snap/route4-before"
  default_route6 >"$STATE/snap/route6-before"
  ipv4_addresses >"$STATE/snap/addr4-before"
  # A missing file stays empty here; the sshd probe requires a non-empty one.
  cat "$AUTHORIZED_KEYS" >"$STATE/snap/authorized-keys-before" 2>/dev/null || true
}

# probe_round [deadline]: one round of every probe against the system $probed. With a deadline (in
# $SECONDS) no probe runs past it; one that no longer fits counts as failed. Sets probes_json,
# probes_failed and probes_cut (the deadline shortened or skipped a probe).
probe_round() {
  local deadline=${1:-} p name out rc limit
  probes_json="[]"
  probes_failed=0
  probes_cut=0
  for p in "$PROBE_DIR"/*; do
    [ -e "$p" ] || continue
    name=${p##*/}
    rc=0
    limit=$PROBE_CMD_TIMEOUT
    if [ -n "$deadline" ] && [ "$((deadline - SECONDS))" -lt "$limit" ]; then limit=$((deadline - SECONDS)); fi
    if [ "$limit" -gt 0 ]; then
      out=$(SNAP="$STATE/snap" SYSTEM="$probed" AUTHORIZED_KEYS="$AUTHORIZED_KEYS" SSHD_CONFIG="$SSHD_CONFIG" \
        timeout --kill-after=10 "$limit" "$p" 2>&1 9>&-) || rc=$?
    else
      rc=124
      out="not run: the probe window is over"
    fi
    # timeout's exit status under a shortened limit: the window ended, not the probe's own time.
    if [ "$limit" -lt "$PROBE_CMD_TIMEOUT" ] && { [ "$rc" = 124 ] || [ "$rc" = 137 ]; }; then probes_cut=1; fi
    out=$(printf '%s' "$out" | clean 400)
    [ "$rc" = 0 ] || probes_failed=1
    probes_json=$(jq -c --arg n "$name" --argjson ok "$([ "$rc" = 0 ] && echo true || echo false)" --arg d "$out" \
      '. + [{name: $n, ok: $ok, detail: $d}]' <<<"$probes_json")
  done
  # No probe at all is a configuration error, not a pass.
  [ "$probes_json" != "[]" ] || probes_failed=1
}

# probe_until_pass: settle, then poll until one round passes or PROBE_TIMEOUT is spent.
probe_until_pass() {
  local deadline complete=""
  sleep "$SETTLE"
  deadline=$((SECONDS + PROBE_TIMEOUT))
  while :; do
    probe_round "$deadline"
    [ "$probes_failed" = 0 ] && return 0
    # A later round cut off by the window says less than the last whole one: report that one.
    if [ "$probes_cut" = 0 ]; then
      complete=$probes_json
    elif [ -n "$complete" ]; then
      probes_json=$complete
    fi
    [ "$((SECONDS + PROBE_INTERVAL))" -lt "$deadline" ] || return 1
    sleep "$PROBE_INTERVAL"
  done
}

log_probes() {
  jq -r '.[] | "probe \(.name): \(if .ok then "ok" else "FAILED" end) \(.detail)"' <<<"$probes_json" |
    while IFS= read -r line; do log "$line"; done
}

# ---- switch and rollback -------------------------------------------------------------------------

# activate <system>: run it now. The profile and the boot default are not touched.
activate() {
  timeout --kill-after=30 "$SWITCH_TIMEOUT" "$1/bin/switch-to-configuration" test 9>&-
}

# make_default <system>: the system profile, then the boot loader's default.
make_default() {
  timeout --kill-after=10 60 nix-env -p "$PROFILE" --set "$1" 9>&- || return 1
  timeout --kill-after=30 "$BOOT_TIMEOUT" "$1/bin/switch-to-configuration" boot 9>&-
}

# write_marker <jq arguments...>: the marker replaces itself in one step and is on disk before
# anything depends on it (a power loss mid-switch must leave it).
write_marker() {
  jq "$@" >"$marker.new"
  sync "$marker.new"
  mv "$marker.new" "$marker"
  sync "$STATE"
}

# Units the new system failed and the old one does not know stay as `not-found failed`.
reset_orphan_failures() {
  local u
  while read -r u; do
    [ -n "$u" ] || continue
    if [ "$(systemctl show -p LoadState --value "$u")" = not-found ]; then
      systemctl reset-failed "$u" || true
    fi
  done < <(failed_units | grep -vxFf "$STATE/snap/failed-before" || true)
}

# roll_back <why>: activate the system recorded in the marker again (once more when that exits
# non-zero or its probes fail), restore the profile and boot default if they had moved, probe, finish
# the run. Used by the run itself and by ExecStopPost. A record that cannot be written (full disk)
# never stops the rollback itself; the marker goes last, so a rollback cut off half way is done again.
roll_back() {
  local why=$1 prev committing attempt rc=0 default_rc=0 ok=0 set_ok=1
  prev=$(jq -r .prev "$marker")
  # Set once the verified switch began to move the profile and boot default.
  committing=$(jq -r '.committing == true' "$marker")
  probed=$prev
  rec '.state = "rolling-back"' || true
  step rollback "$why; back to $prev" || true
  for attempt in 1 2; do
    rc=0
    activate "$prev" || rc=$?
    step rollback-switched "attempt $attempt: switch-to-configuration test exited $rc" || true
    rec '.rollback_exits += [$c]' --argjson c "$rc" || true
    if [ "$attempt" = 1 ] && { [ "$committing" = true ] || [ "$(readlink -f "$PROFILE")" != "$prev" ]; }; then
      make_default "$prev" || default_rc=$?
      step rollback-default "profile and boot default back to $prev: exit $default_rc" || true
    fi
    sleep "$SETTLE"
    reset_orphan_failures || true
    ok=1
    SETTLE=0 probe_until_pass || ok=0
    log_probes || true
    rec '.probes_after_rollback = $p' --argjson p "$probes_json" || true
    if [ "$rc" = 0 ] && [ "$ok" = 1 ]; then break; fi
  done
  [ "$(readlink -f "$PROFILE")" = "$prev" ] || set_ok=0
  # The switch's own exit status does not decide (it is non-zero for any unit that fails to start):
  # the running system, the profile, the boot default and the probes do.
  if [ "$set_ok" = 1 ] && [ "$default_rc" = 0 ] && [ "$ok" = 1 ] && [ "$(readlink -f "$CURRENT_SYSTEM")" = "$prev" ]; then
    finish rolled_back "$why; back on $prev, probes after the rollback pass"
  else
    finish rollback_failed "$why; rollback to $prev failed or its probes fail (profile on it: $set_ok, boot default exit $default_rc, switch exit $rc, probes ok: $ok): the owner must look"
  fi
  rm -f "$marker"
  notify_failure
}

# ---- the run -------------------------------------------------------------------------------------

check_gate() {
  # check_gate [--consume]; sets gate_rc and gate_reason, records the verifier's record id.
  local out id
  gate_rc=0
  # A signed plan pinning the commit is not enough: it must name this unit instance as a target, so a
  # plan that only deploys the commit elsewhere (legion) does not deploy it here.
  out=$(timeout "$CHECK_TIMEOUT" "$VERIFIER" check --repo "$REPO_NAME" --commit "$sha" \
    --require-target "service:$UNIT_PREFIX@$sha.service" --json "$@" 2>"$work/check.err" 9>&-) || gate_rc=$?
  gate_reason=$(jq -r '[.reason, .detail] | map(select(. != null)) | join(": ")' <<<"$out" 2>/dev/null | clean 300) || gate_reason=""
  if [ -z "$gate_reason" ]; then gate_reason=$(clean 300 <"$work/check.err"); fi
  id=$(jq -r '.id // ""' <<<"$out" 2>/dev/null) || id=""
  if [ -n "$id" ]; then rec_str record_id "$id"; fi
  # Exit 0 alone is not a pass: the verdict must say so too.
  if [ "$gate_rc" = 0 ] && [ "$(jq -r '.ok == true' <<<"$out" 2>/dev/null)" != true ]; then
    gate_rc=2
    gate_reason="verifier exited 0 without an ok verdict"
  fi
}

# The locked inputs that live in bare repositories of this host: import each locked rev into a root
# mirror and make the evaluating user's git read that mirror instead of the ssh URL. The URL rewrite
# leaves the approved lock untouched, so nix still checks its narHash.
import_inputs() {
  local lock="$work/flake.lock" hosts_re entry name url rev ref src mirror
  root_git -C "$STATE/repo.git" cat-file blob "$sha:flake.lock" >"$lock" || die import-failed "the commit has no readable flake.lock"
  hosts_re=$(jq -rn --argjson h "$HOMELAB_HOSTS" '$h | map(gsub("[.]"; "[.]")) | join("|")')
  # Every locked git node whose URL names this host.
  jq -r --arg re "^[a-z+]+://([^/@]*@)?($hosts_re)(:[0-9]+)?(/|\$)" '
    [.nodes[] | select((.locked.url // "") | test($re; "i"))
      | [.locked.type, .locked.url, .locked.rev // "", .locked.ref // .original.ref // ""]]
    | unique | .[] | @tsv' "$lock" >"$work/inputs" || die import-failed "cannot parse flake.lock"
  mkdir -m 0755 "$STATE/mirror"
  while IFS=$'\t' read -r type url rev ref; do
    entry=$(jq -c --arg u "$url" '.[$u] // empty' <<<"$LOCAL_INPUTS")
    [ -n "$entry" ] || die import-failed "flake.lock has an input on this host that approvedDeploy.localInputs does not name: $(clean 200 <<<"$url")"
    [ "$type" = git ] || die import-failed "locked input on this host is not of type git: $(clean 200 <<<"$url")"
    name=$(jq -r .name <<<"$entry")
    src=$(jq -r .path <<<"$entry")
    [[ $rev =~ ^[0-9a-f]{40}$ ]] || die import-failed "input $name has no 40-hex locked rev"
    ref=${ref#refs/heads/}
    ref=${ref:-main}
    [[ $ref =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] || die import-failed "input $name has an unusable ref"
    mirror="$STATE/mirror/$name.git"
    [ ! -e "$mirror" ] || die import-failed "input $name is locked at two different revisions; not supported"
    import_commit "$src" "$rev" "$mirror" "$ref" ||
      die import-failed "import of input $name rev $rev from $src failed: $(clean 400 <"$work/import.err")"
    printf '[safe]\n\tdirectory = %s\n[url "file://%s"]\n\tinsteadOf = %s\n' "$mirror" "$mirror" "$url" >>"$work/eval-cfg/git/config"
    rec '.inputs += [{name: $n, url: $u, rev: $r}]' --arg n "$name" --arg u "$url" --arg r "$rev"
    step input-imported "$name $rev"
  done <"$work/inputs"
}

# Evaluate as the dedicated user: fresh HOME and caches for this run, a root-owned empty user
# nix.conf and a root-owned git config; ssh is never used.
evaluate() {
  local home="$work/eval-home" owner
  owner="$(id -u "$EVAL_USER"):$(id -g "$EVAL_USER")" || return 1
  mkdir -m 0700 "$home" || return 1
  chown "$owner" "$home" || return 1
  drop_to "$EVAL_USER" env -i "PATH=$PATH" "HOME=$home" "XDG_CACHE_HOME=$home/cache" \
    "XDG_CONFIG_HOME=$work/eval-cfg" "GIT_CONFIG_GLOBAL=$work/eval-cfg/git/config" GIT_CONFIG_NOSYSTEM=1 \
    "NIX_USER_CONF_FILES=$EMPTY_NIX_CONF" NIX_REMOTE=daemon GIT_TERMINAL_PROMPT=0 GIT_SSH_COMMAND=false \
    timeout --kill-after=30 "$EVAL_TIMEOUT" nix --extra-experimental-features 'nix-command flakes' eval --raw --no-update-lock-file --no-use-registries \
    --option accept-flake-config false "git+file://$STATE/repo.git?ref=main&rev=$sha#$ATTR.drvPath" \
    </dev/null 2>"$work/eval.err" | head -c 1024
}

cleanup() {
  rm -f "$STATE/pending"
  # While the marker exists, ExecStopPost still needs the snapshot and the roots.
  if [ ! -e "$marker" ]; then rm -rf "$STATE/snap" "$STATE/prev-root"; fi
  [ -z "${work:-}" ] || rm -rf "$work"
}

# Anything unexpected still leaves a result. After the switch started, ExecStopPost finishes the run
# (and rolls back), so nothing is written here then.
on_exit() {
  local rc=$? kind=error
  [ "$rc" != 143 ] || kind=interrupted
  if [ -z "$outcome" ] && [ ! -e "$marker" ] && [ -n "$run_file" ]; then
    finish "$kind" "the run ended unexpectedly (exit $rc), see the journal; nothing was switched" || true
  fi
  [ "$locked" = 0 ] || cleanup
}

# The marker of an unverified switch: is the unit that wrote it still there to deal with it?
marker_unit_alive() {
  local unit state
  # An unreadable marker has no live owner: fail closed (refused) and report it.
  unit=$(jq -r .unit "$marker") && [ -n "$unit" ] || return 1
  # This run is that unit: systemd starts it again only after the earlier run and its ExecStopPost ended.
  [ "$unit" != "$UNIT_PREFIX@$sha.service" ] || return 1
  state=$(systemctl show -p ActiveState --value "$unit") || return 0
  case $state in inactive | failed) return 1 ;; esac
  return 0
}

cmd_run() {
  local rc prev out drv diff_out reserve left build_limit
  if ! [[ $sha =~ ^[0-9a-f]{40}$ ]]; then
    log "REFUSED: the instance is not a full lowercase 40-hex commit id"
    exit 2
  fi
  mkdir -p "$STATE/runs"
  chmod 0755 "$STATE" "$STATE/runs"
  new_run_file
  trap on_exit EXIT
  trap 'exit 143' TERM INT
  exec 9>"$STATE/lock"
  if ! flock -n 9; then
    # last.json belongs to the run that holds the lock.
    outcome=busy
    rec '.state = "busy" | .outcome = "busy" | .reason = "another run holds the lock; start again later" | .ended = $e' --arg e "$(now)"
    history_add
    log "result: busy (another run holds the lock)"
    exit 1
  fi
  if [ -e "$marker" ]; then
    # Fail closed, and keep the marker: its owner (or the owner) must resolve it.
    if marker_unit_alive; then
      outcome=busy
      rec '.state = "busy" | .outcome = "busy" | .reason = "an earlier run is still verifying or rolling back" | .ended = $e' --arg e "$(now)"
    else
      outcome=refused
      rec '.state = "refused" | .outcome = "refused" | .reason = $r | .ended = $e' --arg e "$(now)" \
        --arg r "an earlier switch was never verified ($marker, e.g. a reboot mid-switch): the owner checks the system and removes that file"
    fi
    history_add
    log "result: $outcome ($(jq -r .reason "$run_file"))"
    exit 1
  fi
  locked=1
  prune_runs
  # Leftovers of runs cut off before their cleanup; the lock is held, nothing uses them.
  find "$STATE" -mindepth 1 -maxdepth 1 \( -name 'work.*' -o -name snap -o -name prev-root -o -name pending \) -exec rm -rf {} +
  rm -rf "$STATE/repo.git" "$STATE/mirror"
  work=$(mktemp -d "$STATE/work.XXXXXX")
  chmod 0755 "$work"
  step start "commit $sha"

  # 2. the gate: a signed C5 plan record pins this commit and is unused.
  check_gate
  [ "$gate_rc" = 0 ] || die refused "approval check refused (exit $gate_rc): $gate_reason"
  rec '.gate_passed = true'
  step approved "record $(jq -r .record_id "$run_file")"

  # 3. import the commit into root's repository.
  import_commit "$REPO_PATH" "$sha" "$STATE/repo.git" main ||
    die import-failed "import of $sha from $REPO_PATH failed (is the commit pushed?): $(clean 400 <"$work/import.err")"
  step imported "$sha"

  # 4. inputs that live on this host.
  mkdir -p "$work/eval-cfg/git"
  printf '[safe]\n\tdirectory = %s\n' "$STATE/repo.git" >"$work/eval-cfg/git/config"
  import_inputs
  chmod 0755 "$work/eval-cfg" "$work/eval-cfg/git"
  chmod 0644 "$work/eval-cfg/git/config"

  # 6. evaluate as the unprivileged evaluation user.
  rec_str evaluated_by "$EVAL_USER"
  step evaluating "as $EVAL_USER"
  rc=0
  drv=$(evaluate) || rc=$?
  [ "$rc" = 0 ] || die eval-failed "evaluation as $EVAL_USER failed (exit $rc): $(clean 800 <"$work/eval.err")"
  local drv_re="^$STORE_DIR/[0-9a-z]{32}-nixos-system-$HOST_NAME-[A-Za-z0-9+._?=-]+\\.drv\$"
  [[ $drv =~ $drv_re ]] || die eval-failed "the evaluation did not print one nixos-system-$HOST_NAME .drv path"
  { [ -f "$drv" ] && [ ! -L "$drv" ]; } || die eval-failed "$drv is not a regular file in the store"
  rec_str drv "$drv"
  step evaluated "$drv"

  # 7. root only realises that derivation. The switch must not start close to the unit's timeout: keep
  # room for the activation, the probe window, the boot default (nix-env 60 s, boot) and a margin.
  reserve=$((SWITCH_TIMEOUT + 30 + SETTLE + PROBE_TIMEOUT + 10 + 60 + BOOT_TIMEOUT + 30 + 60))
  left=$((RUN_TIMEOUT - SECONDS - reserve))
  [ "$left" -gt 0 ] || die build-failed "no time left for the build in this run (approval not used; start again)"
  build_limit=$BUILD_TIMEOUT
  [ "$left" -ge "$build_limit" ] || build_limit=$left
  mkdir -p "$STATE/root-home"
  chmod 0700 "$STATE/root-home"
  step building "limit $build_limit s"
  rc=0
  out=$(HOME="$STATE/root-home" timeout --kill-after=30 "$build_limit" nix --extra-experimental-features nix-command \
    build --out-link "$STATE/pending" --print-out-paths --no-use-registries "$drv^out" 9>&-) || rc=$?
  [ "$rc" = 0 ] || die build-failed "build failed or timed out (exit $rc, limit $build_limit s); approval not used"
  local out_re="^$STORE_DIR/[0-9a-z]{32}-[A-Za-z0-9+._?=-]+\$"
  { [[ $out =~ $out_re ]] && [ "$(nix-store --query --outputs "$drv")" = "$out" ]; } ||
    die build-failed "the realised path is not the output of $drv; approval not used"
  [ -x "$out/bin/switch-to-configuration" ] || die build-failed "$out has no bin/switch-to-configuration; approval not used"
  # A switch to a system without this unit would take ExecStopPost (the rollback of a cut-off run)
  # away in the middle of the run.
  [ -e "$out/etc/systemd/system/$UNIT_PREFIX@.service" ] ||
    die build-failed "$out has no $UNIT_PREFIX@.service (switching to it would remove this unit mid-run; use deploy-homelab); approval not used"
  rec_str out "$out"
  step built "$out"
  prev=$(readlink -f "$CURRENT_SYSTEM")
  rec_str prev "$prev"
  diff_out=$(nvd --color never diff "$prev" "$out" 9>&-) || diff_out="nvd failed"
  printf '%s\n' "$diff_out"
  rec_str closure_diff "$(printf '%s\n' "$diff_out" | grep -c '^\[' || true) entries changed; $(printf '%s\n' "$diff_out" | tail -n 1)"
  [ "$((RUN_TIMEOUT - SECONDS))" -ge "$reserve" ] ||
    die build-failed "not enough time left to switch, probe and roll back; approval not used; start again"

  # Everything the switch needs, before the approval is spent.
  nix-store --realise "$prev" --add-root "$STATE/prev-root" >/dev/null || die error "cannot root $prev; approval not used"
  snapshot

  # 8. spend the approval.
  check_gate --consume
  [ "$gate_rc" = 0 ] || die consume-refused "the approval could not be consumed (exit $gate_rc): $gate_reason; nothing switched"
  rec '.consumed = true'
  step consumed "record $(jq -r .record_id "$run_file")"

  # 9. switch. The marker makes this run (or ExecStopPost) answer for the result from here on. Only
  # activate: until the probes pass, a reboot boots $prev.
  write_marker -n --arg i "${INVOCATION_ID:-}" --arg s "$sha" --arg r "$run_file" --arg p "$prev" --arg o "$out" \
    --arg u "$UNIT_PREFIX@$sha.service" '{invocation: $i, sha: $s, run: $r, prev: $p, out: $o, unit: $u, committing: false}'
  rec '.state = "switched-unverified"'
  write_last
  step switching "$out (switch-to-configuration test)"
  rc=0
  activate "$out" || rc=$?
  rec '.switch_exit = $c' --argjson c "$rc"
  step switched "switch exited $rc"

  # 10. probes.
  probed=$out
  if [ "$rc" = 0 ]; then
    probe_until_pass || true
  else
    sleep "$SETTLE"
    probe_round "$((SECONDS + PROBE_TIMEOUT))"
  fi
  log_probes
  rec '.probes = $p' --argjson p "$probes_json"
  if [ "$rc" != 0 ] || [ "$probes_failed" != 0 ]; then
    # 11.
    local why="switch exited $rc"
    [ "$rc" != 0 ] || why="probes failed: $(jq -r '[.[] | select(.ok | not) | .name] | join(", ")' <<<"$probes_json")"
    roll_back "$why"
    exit 1
  fi
  # 12. verified: now the profile and the boot default.
  write_marker '.committing = true' "$marker"
  step verified "probes pass; making $out the boot default"
  rc=0
  make_default "$out" || rc=$?
  rec '.boot_exit = $c' --argjson c "$rc"
  if [ "$rc" != 0 ]; then
    roll_back "the probes passed, but making $out the boot default failed (exit $rc)"
    exit 1
  fi
  finish deployed "switched to $out, probes pass, it is the boot default"
  rm -f "$marker"
}

# ExecStopPost: the run ended without a result (killed, timeout, stop, crash).
cmd_stop_post() {
  local inv=${INVOCATION_ID:-} f
  [[ $sha =~ ^[0-9a-f]{40}$ ]] || exit 0
  [ -n "$inv" ] && [ -d "$STATE/runs" ] || exit 0
  # A run started in the meantime only looks at the marker and leaves.
  exec 9>"$STATE/lock"
  flock -w "$LOCK_WAIT" 9 || log "the lock is still held; continuing"
  if [ -e "$marker" ] && [ "$(jq -r .invocation "$marker")" = "$inv" ]; then
    run_file=$(jq -r .run "$marker")
    locked=1
    roll_back "the run was cut off with the switch unverified (result ${SERVICE_RESULT:-?}, exit ${EXIT_STATUS:-?})"
    rm -rf "$STATE/snap" "$STATE/prev-root" "$STATE/pending"
    find "$STATE" -mindepth 1 -maxdepth 1 -name 'work.*' -exec rm -rf {} +
    exit 0
  fi
  for f in "$STATE"/runs/*-"${sha:0:12}"*.json; do
    [ -e "$f" ] || continue
    [ "$(jq -r '.invocation + " " + .state' "$f")" = "$inv running" ] || continue
    run_file=$f
    finish interrupted "the unit ended without a result (result ${SERVICE_RESULT:-?}, exit ${EXIT_STATUS:-?}); nothing was switched"
  done
}

# At boot (nixos-approved-deploy-unverified.service): a switch that was never verified is never
# silent. It only reports: no switch, no rollback, the marker stays for the owner.
cmd_boot_check() {
  [ -e "$marker" ] || exit 0
  if marker_unit_alive; then
    log "the unit of the unverified switch is at work; nothing to report"
    exit 0
  fi
  sha=$(jq -r '.sha // ""' "$marker" 2>/dev/null) || sha=""
  [[ $sha =~ ^[0-9a-f]{40}$ ]] || sha=""
  log "UNVERIFIED SWITCH: $marker is left (commit ${sha:-unknown}, e.g. a reboot or a cut-off rollback); nothing is done automatically, deploys are refused until the owner checks the system and removes that file"
  notify_failure
}

main() {
  umask 0022
  local cmd=${1:-}
  sha=${2:-}
  run_file="" outcome="" locked=0 work="" probes_json="[]" probes_failed=0 probes_cut=0 probed="" gate_rc=0 gate_reason=""
  marker="$STATE/unverified.json"
  case $cmd in
    run) cmd_run ;;
    stop-post) cmd_stop_post ;;
    boot-check) cmd_boot_check ;;
    *)
      echo "usage: $0 run|stop-post <40-hex commit> | boot-check" >&2
      exit 2
      ;;
  esac
}

main "$@"
