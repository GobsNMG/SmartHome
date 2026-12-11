#!/usr/bin/env bash
# Opens the dashboard full screen on the Pi's own touchscreen, signed in
# without the API token (docs/SECURITY_AUDIT.md §3): the hub keeps a one-time
# secret in a file only the smarthome-kiosk group can read, and the page
# trades it for a session cookie. The secret travels in the URL fragment,
# which the browser never sends over the network, through a page in this
# user's own runtime folder, so it never shows on a command line either.
#
# Autostart at login: deploy/kiosk/smarthome-kiosk.desktop (scripts/install.sh
# puts it in ~/.config/autostart). Close the kiosk with the power button in
# the dashboard's top bar (admin PIN) or Alt+F4.
set -euo pipefail
URL="${SMARTHOME_KIOSK_URL:-http://127.0.0.1:8080}"
SECRET_FILE="${SMARTHOME_KIOSK_BOOTSTRAP:-/run/smarthome/kiosk.bootstrap}"

# Wait for the hub to answer (its public health check) before opening.
for _ in $(seq 1 60); do
  curl -fs --max-time 2 "$URL/api/health" >/dev/null && break
  sleep 1
done

open="$URL/"
if [ -r "$SECRET_FILE" ]; then
  umask 077
  page="${XDG_RUNTIME_DIR:-$(mktemp -d)}/smarthome-kiosk.html"
  # location.replace keeps the window's history one page long, which the
  # dashboard needs to close itself.
  printf '<!doctype html><meta charset="utf-8"><title>Smart Home</title><script>location.replace("%s/#kiosk-bootstrap=%s")</script>\n' \
    "$URL" "$(tr -cd 'A-Za-z0-9_-' < "$SECRET_FILE")" > "$page"
  open="file://$page"
else
  echo "kiosk.sh: cannot read $SECRET_FILE: the screen will ask for the token" \
    "(is $(id -un) in the smarthome-kiosk group? log in again after joining it)" >&2
fi

# The session lives in memory (incognito), so Chromium needs no desktop
# keyring: without --password-store=basic it asks at every boot to unlock
# one, on top of the dashboard (autologin leaves the keyring locked).
# --autoplay-policy: the building's warning sounds its siren even when
# nobody has touched the screen since it started (web/src/lib/siren.ts).
exec chromium --kiosk --incognito --password-store=basic --noerrdialogs --disable-infobars \
  --disable-translate --disable-features=TranslateUI --overscroll-history-navigation=0 \
  --disable-pinch --check-for-update-interval=31536000 --ozone-platform=wayland \
  --autoplay-policy=no-user-gesture-required \
  "$open"
