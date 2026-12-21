# t3-db-snapshot: stream a dump of the T3 state DB to homelab (~/backups/t3, the newest $SNAP_KEEP stay there) and
# hard-link the newest one as ~/backups/t3-latest/statev2-latest.sql.zst, the only copy homelab's restic takes off-site.
# Env overrides (tests): T3_DB, SNAP_SSH, SNAP_SSH_TARGET, SNAP_SSH_OPTS, SNAP_KEEP. Test: t3-db-snapshot-test.sh.
db=${T3_DB:-$HOME/.t3/userdata/statev2.sqlite}
ssh_cmd=${SNAP_SSH:-ssh}
target=${SNAP_SSH_TARGET:-homelab}
keep=${SNAP_KEEP:-7}
name=statev2-$(date +%Y%m%dT%H%M%S).sql.zst
# shellcheck disable=SC2206
ssh_opts=(-o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=30 -o ServerAliveCountMax=4 -o ForwardAgent=no ${SNAP_SSH_OPTS:-})
remote() { "$ssh_cmd" "${ssh_opts[@]}" "$target" "$1"; }

qc=$(nice -n 10 sqlite3 -readonly "$db" 'PRAGMA quick_check' | head -n 1)
if [ "$qc" != ok ]; then
  echo "t3-db-snapshot: quick_check says '$qc', aborting" >&2
  exit 1
fi

ok=0
cleanup_remote() {
  if [ "$ok" != 1 ]; then
    remote "rm -f ~/backups/t3/$name.part" || true
  fi
}
trap cleanup_remote EXIT

# Drop leftovers of earlier failed runs, then stream one read transaction:
# no local copy of the 3+ GB DB is written.
remote "umask 077; mkdir -p ~/backups/t3 ~/backups/t3-latest && find ~/backups/t3 -name '*.part' -delete"
# --rsyncable keeps unchanged parts of two dumps byte-identical, so restic can deduplicate them.
nice -n 10 sqlite3 -readonly "$db" .dump | nice -n 10 zstd -T0 -3 --rsyncable -q |
  remote "umask 077; cat > ~/backups/t3/$name.part"

# Verify on the far side (valid zstd, dump ends with COMMIT;), publish atomically,
# link it for the off-site backup, and only then prune to the newest $keep.
remote "cd ~/backups/t3 && zstd -tq $name.part \
  && zstd -dcq $name.part | tail -n 1 | grep -qx 'COMMIT;' && mv $name.part $name \
  && ln -f $name ../t3-latest/statev2-latest.sql.zst \
  && ls -1 statev2-*.sql.zst | sort -r | tail -n +$((keep + 1)) | xargs -r rm -- \
  && ls -1 statev2-*.sql.zst | wc -l && ls -l $name"
ok=1
echo "t3-db-snapshot: wrote $target:backups/t3/$name"
