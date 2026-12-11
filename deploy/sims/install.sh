#!/bin/bash
# Installs the simulated apartments on this Pi: the hub's own program with
# -sim, one systemd service each, on 127.0.0.1 only (deploy/sims/README.md).
#   sudo deploy/sims/install.sh [count]      count: 1 to 9, 5 if left out
# Writes, and changes nothing else:
#   /etc/systemd/system/smarthome-sim@.service
#   /etc/smarthome/sim-N.env               root, 0600: port, token, PIN (kept if there)
#   /usr/local/bin/smarthome-demo
#   ~/.config/smarthome-demo/sims          the desktop user, 0600: the same, for smarthome-demo
# then starts smarthome-sim@1..N, which start again at every boot. Prints no secret.
# To undo: sudo systemctl disable --now smarthome-sim@{1..5}, then delete those files.
set -euo pipefail
[ "$(id -u)" -eq 0 ] || { echo "run it with sudo" >&2; exit 1; }
user="${SUDO_USER:?run it with sudo, from the desktop user}"
count="${1:-5}"
[[ "$count" =~ ^[1-9]$ ]] || { echo "count: 1 to 9" >&2; exit 1; }
here="$(cd "$(dirname "$0")" && pwd)"
bin=/opt/smarthome/bin/smarthome
[ -x "$bin" ] || { echo "no $bin: install the hub first (scripts/install.sh)" >&2; exit 1; }
grep -qa -- 'building-url' "$bin" || { echo "$bin predates the building's alarms: install the new program first" >&2; exit 1; }

home="$(getent passwd "$user" | cut -d: -f6)"
group="$(id -gn "$user")"
umask 077

random_pin() { # 6 digits, none of the obvious ones
  local p
  while :; do
    p="$(od -An -N4 -tu4 /dev/urandom | tr -d ' ')"; p="$(printf '%06d' $((p % 1000000)))"
    [[ "$p" =~ ^(.)\1+$ || "012345678901234567890" == *"$p"* || "987654321098765432109" == *"$p"* ]] || break
  done
  echo "$p"
}

install -m 0644 "$here/smarthome-sim@.service" /etc/systemd/system/
install -m 0755 "$here/smarthome-demo" /usr/local/bin/
[ -d "$home/.config" ] || install -d -m 0700 -o "$user" -g "$group" "$home/.config"
install -d -m 0700 -o "$user" -g "$group" "$home/.config/smarthome-demo"

conf="$(mktemp)"
trap 'rm -f "$conf"' EXIT
for i in $(seq 1 "$count"); do
  env="/etc/smarthome/sim-$i.env"
  if [ ! -s "$env" ]; then
    printf '%s\n' "# Simulated apartment $i (deploy/sims). Root only: its token and PIN." \
      "SMARTHOME_ENV=development" \
      "SMARTHOME_ADDR=127.0.0.1:$((8100 + i))" \
      "SMARTHOME_API_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
      "SMARTHOME_PIN=$(random_pin)" \
      "SMARTHOME_HOME_NAME=Simulated apartment $i" >"$env"
    chmod 600 "$env"
  fi
  printf '%s %s %s %s\n' "$i" \
    "$(sed -n 's/^SMARTHOME_ADDR=127\.0\.0\.1://p' "$env")" \
    "$(sed -n 's/^SMARTHOME_API_TOKEN=//p' "$env")" \
    "$(sed -n 's/^SMARTHOME_PIN=//p' "$env")" >>"$conf"
done
install -m 0600 -o "$user" -g "$group" "$conf" "$home/.config/smarthome-demo/sims"

systemctl daemon-reload
failed=0
for i in $(seq 1 "$count"); do
  systemctl enable -q "smarthome-sim@$i"
  systemctl restart "smarthome-sim@$i"
done
for i in $(seq 1 "$count"); do
  port=$((8100 + i)) ok=""
  for _ in $(seq 1 20); do
    curl -sf -o /dev/null "http://127.0.0.1:$port/api/health" && { ok=1; break; }
    sleep 1
  done
  if [ -n "$ok" ]; then
    pid="$(systemctl show -p MainPID --value "smarthome-sim@$i")"
    rss="$(ps -o rss= -p "$pid" 2>/dev/null | tr -d ' ')"
    echo "apartment $i: answering on 127.0.0.1:$port, $(( ${rss:-0} / 1024 )) MB"
  else
    echo "apartment $i: NOT answering on 127.0.0.1:$port" >&2
    journalctl -u "smarthome-sim@$i" -n 15 --no-pager -o cat >&2 || true
    failed=1
  fi
done
echo "sandbox: $(systemd-analyze security "smarthome-sim@1.service" --no-pager 2>/dev/null | tail -n1)"
exit "$failed"
