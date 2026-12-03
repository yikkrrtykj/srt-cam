#!/usr/bin/env bash
# Capture the running ten-channel V4 deployment for a later image and data rollback.
set -euo pipefail
umask 077

if [[ $# -ne 4 ]]; then
  echo "Usage: bash scripts/backup-deployment.sh COMPOSE CONFIG_DIR DB_FILE NEW_BACKUP_DIR" >&2
  exit 2
fi
compose=$1
config=$2
db=$3
backup=$4
for input in "$compose" "$config/config.json" "$config/event-sheet.json" "$db"; do
  if [[ ! -f "$input" ]]; then
    echo "Required file missing: $input" >&2
    exit 1
  fi
done
engine_id=$(docker inspect --type container --format '{{.Image}}' srt-cam1)
camd_id=$(docker inspect --type container --format '{{.Image}}' srt-camd)
for id in "$engine_id" "$camd_id"; do
  [[ $id =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "Invalid container image ID: $id" >&2; exit 1; }
done
for channel in {2..10}; do
  if [[ $(docker inspect --type container --format '{{.Image}}' "srt-cam$channel") != "$engine_id" ]]; then
    echo "srt-cam$channel uses a different image. Save an inventory of this mixed deployment first." >&2
    exit 1
  fi
done
mkdir -- "$backup"
engine_image="local-srt-engine:rollback-${engine_id#sha256:}"
camd_image="srt-camd:rollback-${camd_id#sha256:}"
docker tag "$engine_id" "$engine_image"
docker tag "$camd_id" "$camd_image"
cp -p -- "$compose" "$backup/compose.yml"
cp -p -- "$config/config.json" "$config/event-sheet.json" "$backup/"
# SQLite's dot-command parser treats quotes and backslashes in output paths as syntax.
# Run it inside the backup directory using a fixed basename.
db=$(realpath -- "$db")
(
  cd -- "$backup"
  sqlite3 -readonly "$db" -cmd '.timeout 5000' '.backup telemetry.db'
  [[ $(sqlite3 -readonly telemetry.db 'PRAGMA quick_check;') == ok ]]
)
# An older Compose file can hardcode local-srt-engine:v4.
{
  printf 'services:\n'
  for channel in {1..10}; do
    printf '  srt-cam%s:\n    image: %s\n' "$channel" "$engine_image"
  done
} > "$backup/compose.rollback.yml"
docker image save --output "$backup/images.tar" "$engine_image" "$camd_image"
printf 'SRT_CAM_ENGINE_IMAGE=%s\nSRT_CAM_CAMD_IMAGE=%s\nENGINE_IMAGE_ID=%s\nCAMD_IMAGE_ID=%s\n' \
  "$engine_image" "$camd_image" "$engine_id" "$camd_id" > "$backup/images.env"
echo "Verified backup: $backup"
