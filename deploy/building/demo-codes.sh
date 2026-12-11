#!/usr/bin/env bash
# Link codes for several apartments at once, from the building's own computer
# (the screen answers on 127.0.0.1 only). Asks the building's PIN once; it is
# never on the command line or in a file.
#
#   ./demo-codes.sh "Ap. 2:1" "Ap. 3:1" "Ap. 4:2" "Ap. 5:2" "Ap. 6:2" > codes.txt
#
# Each argument is "name:floor" (0 = ground floor). Prints one line per
# apartment, "name<TAB>floor<TAB>address<TAB>code"; the Pi links its simulated
# apartments from these lines (smarthome-demo link). Codes work once, for 10
# minutes: codes.txt is worth nothing after that.
set -euo pipefail
screen="${SMARTHOME_SCREEN:-http://127.0.0.1:8090}"
[ $# -gt 0 ] || set -- "Ap. 2:1" "Ap. 3:1" "Ap. 4:2" "Ap. 5:2" "Ap. 6:2"

if [ -t 0 ]; then read -rsp "Building PIN: " pin; echo >&2; else read -r pin; fi
[[ "$pin" =~ ^[0-9]{4,12}$ ]] || { echo "the PIN is digits only" >&2; exit 1; }

jar="$(mktemp)"; trap 'rm -f "$jar"' EXIT
post() { # path json: the PIN goes in on stdin, not on the command line
  curl -fsS -b "$jar" -c "$jar" -H 'Content-Type: application/json' -H 'X-Smarthome: 1' \
    --data-binary @- "$screen$1" <<<"$2"
}
post /api/auth/pin-session "{\"pin\":\"$pin\"}" >/dev/null || { echo "wrong PIN, or the building is not running" >&2; exit 1; }

for apt in "$@"; do
  name="${apt%:*}"; floor="${apt##*:}"
  [[ "$floor" =~ ^[0-9]{1,3}$ && -n "$name" && "$name" != *'"'* && "$name" != *\\* ]] || { echo "bad apartment \"$apt\" (name:floor)" >&2; exit 1; }
  out="$(post /api/building/apartments/code "{\"name\":\"$name\",\"floor\":$floor,\"pin\":\"$pin\"}")"
  code="$(sed -n 's/.*"code":"\([^"]*\)".*/\1/p' <<<"$out")"
  url="$(sed -n 's/.*"url":"\([^"]*\)".*/\1/p' <<<"$out")"
  [ -n "$code" ] || { echo "no code for $name: $out" >&2; exit 1; }
  printf '%s\t%s\t%s\t%s\n' "$name" "$floor" "$url" "$code"
done
echo "$# codes, valid for 10 minutes" >&2
