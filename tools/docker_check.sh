#!/bin/sh
# Builds the image and checks it starts as uid 1000 on a bind mount, with no
# root and a read-only root filesystem, and that a mount it cannot write is
# refused with a reason. Needs Docker and sudo; run by the maintainer.
set -eu

image="${1:-rllmx-docker-check}"
work="$(mktemp -d "${PWD}/.docker-check.XXXXXX")"
cleanup() {
  docker rm -f rllmx-check-a >/dev/null 2>&1 || true
  sudo rm -rf "$work"
}
trap cleanup EXIT

docker build --pull -t "$image" .

echo "1: an empty bind mount owned by 1000"
owned="$work/owned"
mkdir -p "$owned"
sudo chown 1000:1000 "$owned"
docker run -d --name rllmx-check-a --read-only --cap-drop ALL --tmpfs /tmp \
  -v "$owned:/usr/local/rllmx/storage" "$image" >/dev/null
sleep 8
docker logs rllmx-check-a 2>&1 | tail -n 5
db="$owned/app/db/data.sqlite"
test -f "$db" || { echo "FAIL: no database was created"; exit 1; }
test "$(stat -c %u "$db")" = "1000" || { echo "FAIL: the database is not owned by 1000"; exit 1; }
docker rm -f rllmx-check-a >/dev/null

echo "2: a mount that uid 1000 cannot write"
refused="$work/refused"
mkdir -p "$refused"
sudo chown 0:0 "$refused"
chmod 0755 "$refused"
if out="$(docker run --rm -v "$refused:/usr/local/rllmx/storage" "$image" 2>&1)"; then
  echo "FAIL: the process started on a mount it cannot write"
  exit 1
fi
printf '%s\n' "$out" | grep -q "cannot create the db folder" || { echo "FAIL: the refusal did not say why: $out"; exit 1; }

echo "ok"
