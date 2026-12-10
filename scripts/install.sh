#!/usr/bin/env bash
# Installs the SmartHome hub as its own unprivileged service
# (docs/SECURITY_AUDIT.md §5, deploy/README.md). From the repository, as root:
#
#   sudo scripts/install.sh [--desktop-user NAME] [--data-from DIR] [--model FILE]
#
#   --desktop-user  who is logged in on the Pi's screen (default: who ran sudo)
#   --data-from     a data folder to copy in (users, activity log, snapshots),
#                   only when /var/lib/smarthome holds none yet
#   --model         the YOLOX nano ONNX model for AI person detection
#
# It installs files only: no service is started, stopped or removed. Whatever
# it replaces goes first into /var/backups/smarthome/before-install-<time>.tar.gz.
set -euo pipefail

desktop_user="${SUDO_USER:-admin}"
data_from=""
model=""
while [ $# -gt 0 ]; do
  case "$1" in
    --desktop-user) desktop_user="$2"; shift 2 ;;
    --data-from) data_from="$2"; shift 2 ;;
    --model) model="$2"; shift 2 ;;
    *) echo "install.sh: unknown option $1" >&2; exit 2 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh: run it with sudo" >&2
  exit 1
fi
repo="$(cd "$(dirname "$0")/.." && pwd)"
if [ ! -x "$repo/bin/smarthome" ]; then
  echo "install.sh: build the hub first (see deploy/README.md)" >&2
  exit 1
fi
if ! id "$desktop_user" >/dev/null 2>&1; then
  echo "install.sh: no user $desktop_user" >&2
  exit 1
fi
desktop_home="$(getent passwd "$desktop_user" | cut -d: -f6)"
desktop_group="$(id -gn "$desktop_user")"
autostart="$desktop_home/.config/autostart"

# 1. Back up what this replaces.
replaced=()
for f in /etc/systemd/system/smarthome-hub.service /etc/systemd/system/smarthome-time.service \
  /etc/smarthome /opt/smarthome "$autostart/smarthome-kiosk.desktop"; do
  if [ -e "$f" ]; then replaced+=("$f"); fi
done
if [ ${#replaced[@]} -gt 0 ]; then
  install -d -m 0700 /var/backups/smarthome
  backup="/var/backups/smarthome/before-install-$(date +%Y%m%d-%H%M%S).tar.gz"
  (umask 077 && tar -czf "$backup" "${replaced[@]}" 2>/dev/null)
  echo "backup: $backup"
fi

# 2. The service's own user (no login), and the group whose members, the
#    desktop user of the Pi's screen, may read the kiosk's one-time secret.
getent group smarthome-kiosk >/dev/null || groupadd --system smarthome-kiosk
if ! id smarthome >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /var/lib/smarthome --no-create-home \
    --shell /usr/sbin/nologin smarthome
fi
usermod -a -G dialout,video,smarthome-kiosk smarthome
usermod -a -G smarthome-kiosk "$desktop_user"

# 3. The program, read-only for the service.
install -d -m 0755 /opt/smarthome /opt/smarthome/bin
install -m 0755 "$repo/bin/smarthome" /opt/smarthome/bin/smarthome
install -m 0755 "$repo/scripts/kiosk.sh" "$repo/scripts/healthcheck.sh" "$repo/scripts/settime.sh" /opt/smarthome/bin/
if [ -n "$model" ]; then
  install -d -m 0755 /opt/smarthome/ai
  install -m 0644 "$model" /opt/smarthome/ai/yolox_nano.onnx
fi

# 4. The secrets, root's only: systemd reads them before it drops to the
#    service user, who never needs the file. An existing file is kept.
install -d -m 0700 -o root -g root /etc/smarthome
fresh_env=no
if [ ! -e /etc/smarthome/smarthome.env ]; then
  install -m 0600 -o root -g root "$repo/deploy/smarthome.env.example" /etc/smarthome/smarthome.env
  fresh_env=yes
fi

# 5. The data, the service's only (0700).
install -d -m 0700 -o smarthome -g smarthome /var/lib/smarthome
if [ -n "$data_from" ]; then
  if [ -e /var/lib/smarthome/users.json ]; then
    echo "data: /var/lib/smarthome already has users.json, nothing copied"
  else
    cp -a "$data_from"/. /var/lib/smarthome/
    rm -f /var/lib/smarthome/kiosk_sessions.json
    chown -R smarthome:smarthome /var/lib/smarthome
    echo "data: copied from $data_from"
  fi
fi

# 6. The units, and the kiosk's autostart entry for the desktop user.
install -m 0644 "$repo/deploy/systemd/smarthome-hub.service" "$repo/deploy/systemd/smarthome-time.service" \
  /etc/systemd/system/
if [ ! -d "$autostart" ]; then
  install -d -m 0755 -o "$desktop_user" -g "$desktop_group" "$autostart"
fi
install -m 0644 -o "$desktop_user" -g "$desktop_group" "$repo/deploy/kiosk/smarthome-kiosk.desktop" "$autostart/"
systemctl daemon-reload

echo
echo "Installed; no service was started or stopped. Next (deploy/README.md):"
if [ "$fresh_env" = yes ]; then
  echo "  - fill in the secrets: sudoedit /etc/smarthome/smarthome.env"
fi
echo "  - switch over:  sudo systemctl disable --now smarthome-new.service"
echo "                  sudo systemctl enable --now smarthome-hub.service"
echo "  - check:        /opt/smarthome/bin/healthcheck.sh"
echo "  - log out and in again (or reboot), so $desktop_user is in smarthome-kiosk"
echo "    and the Pi's screen signs in by itself."
