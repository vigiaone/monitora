# shellcheck shell=bash
# checks.d/10-disk.sh — uso de disco (bytes) e inode por mount.
# Alerta imediato (min_duration=0): disco cheio não espera.

_gib() { awk -v k="$1" 'BEGIN{printf "%.1f", k/1024/1024}'; }

_disk_blocklist='tmpfs|devtmpfs|overlay|squashfs|efivarfs|proc|sysfs|cgroup|cgroup2|mqueue|nsfs|tracefs|debugfs|autofs|binfmt_misc|configfs|ramfs|fuse.gvfsd-fuse|fuseblk'

check_run_disk() {
  [ "${SKIP_HOST:-0}" = "1" ] && return   # host inacessível (reach BAD)
  local out bytes inodes
  out=$(run_on "$CUR_HOST" 'LC_ALL=C df -P -T -k 2>/dev/null; echo "==INODES=="; LC_ALL=C df -P -T -i 2>/dev/null') \
    || { log "warn: df falhou em ${CUR_LABEL}"; return; }
  bytes=$(printf '%s\n' "$out"  | sed -n '1,/==INODES==/p' | grep -v '==INODES==')
  inodes=$(printf '%s\n' "$out" | sed -n '/==INODES==/,$p'  | grep -v '==INODES==')

  # bytes: fs type size used avail cap mount
  local fs type size used avail cap mount pct
  while read -r fs type size used avail cap mount; do
    [ "$fs" = "Filesystem" ] && continue
    printf '%s' "$type" | grep -qE "^(${_disk_blocklist})$" && continue
    [ -z "$mount" ] && continue
    pct=${cap%\%}
    case "$pct" in ''|*[!0-9]*) continue;; esac
    if [ "$pct" -ge "$DISK_PCT" ]; then
      report "disk" "$mount" "BAD" "${pct}% usado (limite ${DISK_PCT}%)" "livre $(_gib "$avail")GiB" 0
    else
      report "disk" "$mount" "OK" "${pct}% usado" "" 0
    fi
  done <<<"$bytes"

  # inodes: fs type inodes iused ifree iusepct mount
  local ino iused ifree ipct
  while read -r fs type ino iused ifree ipct mount; do
    [ "$fs" = "Filesystem" ] && continue
    printf '%s' "$type" | grep -qE "^(${_disk_blocklist})$" && continue
    [ -z "$mount" ] && continue
    pct=${ipct%\%}
    case "$pct" in ''|*[!0-9]*) continue;; esac
    if [ "$pct" -ge "$DISK_INODE_PCT" ]; then
      report "inode" "$mount" "BAD" "inode ${pct}% usado (limite ${DISK_INODE_PCT}%)" "livre ${ifree}" 0
    else
      report "inode" "$mount" "OK" "inode ${pct}% usado" "" 0
    fi
  done <<<"$inodes"
}
register_check check_run_disk
