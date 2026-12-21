#!/usr/bin/env bash
# Tests t3-db-snapshot.sh without a build: a small DB and a stub ssh that runs the remote command in a throw-away home,
# under `set -euo pipefail` as writeShellApplication does. Needs sqlite3 and zstd.
# Run: nix shell --inputs-from . nixpkgs#sqlite nixpkgs#zstd -c bash hosts/legion/t3-db-snapshot-test.sh
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/home"

# The last argument is the remote command. FAKE_CORRUPT=1 damages the stream on its way.
cat >"$tmp/ssh" <<'EOF'
#!/usr/bin/env bash
cd "$REMOTE_HOME"
if [[ "${FAKE_CORRUPT:-}" == 1 && "${!#}" == *"cat > "* ]]; then
  head -c 40 | HOME="$REMOTE_HOME" bash -c "${!#}"
  exit 0
fi
HOME="$REMOTE_HOME" bash -c "${!#}"
EOF
chmod +x "$tmp/ssh"
sqlite3 "$tmp/db.sqlite" "create table t(x); insert into t values ('one'),('two');"
export REMOTE_HOME="$tmp/home" SNAP_SSH="$tmp/ssh" T3_DB="$tmp/db.sqlite" SNAP_KEEP=2
dumps="$tmp/home/backups/t3" latest="$tmp/home/backups/t3-latest/statev2-latest.sql.zst"

fails=0
run() { bash -euo pipefail "$here/t3-db-snapshot.sh" >"$tmp/out" 2>&1; }
newest() { find "$dumps" -name 'statev2-*.zst' | sort | tail -n 1; }
count() { find "$dumps" -name "$1" | wc -l | tr -d ' '; }
check() {
  if [[ "$2" == "$3" ]]; then echo "ok   $1"; else
    echo "FAIL $1: got '$2', want '$3'"
    fails=$((fails + 1))
  fi
}

run
check "the dump restores" "$(zstd -dcq "$latest" | sqlite3 :memory: '.read /dev/stdin' 'select count(*) from t')" 2
check "latest is a hard link to the newest dump" "$([[ "$latest" -ef "$(newest)" ]] && echo yes)" yes
for old in 20200101T000000 20200102T000000; do echo old >"$dumps/statev2-$old.sql.zst"; done
sqlite3 "$tmp/db.sqlite" "insert into t values ('three');"
sleep 1.1 # the name has seconds
run
check "pruned to the newest two" "$(count 'statev2-*.zst')/$(count 'statev2-2020*')" 2/0
check "latest moved to the new dump" "$([[ "$latest" -ef "$(newest)" ]] && echo yes)" yes
before=$(stat -c %i "$latest")
sleep 1.1
rc=0
FAKE_CORRUPT=1 run || rc=$?
check "a damaged stream fails the run" "$((rc != 0))" 1
check "and leaves latest and no .part" "$([[ "$(stat -c %i "$latest")" == "$before" ]] && echo same)/$(count '*.part')" same/0

if ((fails)); then
  cat "$tmp/out"
  echo "$fails failed"
  exit 1
fi
echo "all passed"
