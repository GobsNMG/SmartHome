#!/usr/bin/env bash
# Builds what the laptop needs for the building's alarm hub, on any machine
# with Go (the Pi included): a static Linux/amd64 program with the dashboard
# inside, and smarthome-building.tar.gz to copy to the laptop.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
cd "$root"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags='-s -w' \
  -o "$here/smarthome-amd64" ./cmd/smarthome
cd "$here"
# The image's empty /data (git keeps no empty folder): the hub's own user only.
mkdir -p rootfs/data && chmod 700 rootfs/data
sha256sum smarthome-amd64 > smarthome-amd64.sha256
tar -czf smarthome-building.tar.gz --transform 's,^,smarthome-building/,' \
  Dockerfile compose.yml building.env.example .env.example README.md demo-codes.sh rootfs smarthome-amd64 smarthome-amd64.sha256
echo "built: $here/smarthome-building.tar.gz ($(du -h smarthome-building.tar.gz | cut -f1))"
