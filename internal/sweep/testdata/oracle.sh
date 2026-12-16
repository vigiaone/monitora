#!/usr/bin/env bash
# Drives the bash version's report() (lib/common.sh given as $1) through the scenarios on
# stdin and prints what it did, to compare with the Go state machine (oracle_test.go).
# Scenario lines:  T <now> <BAD|OK> <min_duration> <renotify>   one observation
#                  A <mode> <until>                             write an ack (mode: mute|<sec>)
#                  U                                            remove the ack
#                  R                                            reset (new key, no ack)
set -u
BASE="$(mktemp -d)"; trap 'rm -rf "$BASE"' EXIT
. "$1"
mkdir -p "$STATE_DIR" "$ACK_DIR"
NOW=0; now() { echo "$NOW"; }
CUR_LABEL=web-1; n=0
key() { mk_key "$CUR_LABEL" disk "/var/lib"; }
while read -r op a b c d; do
  case "$op" in
    R) n=$((n+1)); CUR_LABEL="web-$n"; echo "reset";;
    A) printf '%s|%s|%s|disk|/var/lib|x\n' "$a" "$b" "$CUR_LABEL" >"${ACK_DIR}/$(key)"; echo "ack $a $b";;
    U) rm -f "${ACK_DIR}/$(key)"; echo "unack";;
    T) NOW="$a"; RENOTIFY="$d"; EV_NEW=(); EV_RENOTIFY=(); EV_RECOVERY=()
       report disk /var/lib "$b" "91% used" "free 1.0GiB" "$c"
       ev=-; [ "${#EV_NEW[@]}" -gt 0 ] && ev="NEW:${EV_NEW[0]}"
       [ "${#EV_RENOTIFY[@]}" -gt 0 ] && ev="RENOTIFY:${EV_RENOTIFY[0]}"
       [ "${#EV_RECOVERY[@]}" -gt 0 ] && ev="RECOVERY:${EV_RECOVERY[0]}"
       ack=0; [ -f "${ACK_DIR}/$(key)" ] && ack=1
       echo "t=$a $b -> $(cat "${STATE_DIR}/$(key)") ev=$ev ack=$ack";;
  esac
done
