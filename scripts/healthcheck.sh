#!/usr/bin/env bash
# Says whether the hub is up, without showing any secret: the service, the
# addresses it listens on, the public health check, that the API refuses
# requests without a token, and whether this user can read the kiosk secret.
# Exits non-zero when something is wrong.
set -uo pipefail
URL="${SMARTHOME_URL:-http://127.0.0.1:8080}"
SECRET_FILE="${SMARTHOME_KIOSK_BOOTSTRAP:-/run/smarthome/kiosk.bootstrap}"
status=0

state="$(systemctl is-active smarthome-hub.service 2>/dev/null)"
echo "service smarthome-hub: ${state:-unknown}"
[ "$state" = active ] || status=1

echo "listening on:"
ss -ltn 2>/dev/null | awk 'NR > 1 && $4 ~ /:8080$/ { print "  " $4 }'

if body="$(curl -fsS --max-time 3 "$URL/api/health" 2>&1)"; then
  echo "health: $body"
else
  echo "health: no answer from $URL ($body)"
  status=1
fi

code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$URL/api/state")"
echo "state without a token: HTTP $code (401 expected)"
[ "$code" = 401 ] || status=1

if [ -r "$SECRET_FILE" ]; then
  echo "kiosk secret: readable by $(id -un)"
elif [ -e "$SECRET_FILE" ]; then
  echo "kiosk secret: not readable by $(id -un) (is it in smarthome-kiosk? log in again after joining)"
else
  echo "kiosk secret: $SECRET_FILE missing (is smarthome-hub running?)"
fi
exit "$status"
