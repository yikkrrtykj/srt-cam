#!/usr/bin/env bash
# Run only against a disposable Linux Docker host with the ten SRT-CAM ports free.
set -euo pipefail

base_commit=${1:?Provide the exact V4.0.0 commit to qualify against}
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
project="srt-cam-qualification"
state="$scratch/state"
config="$scratch/config"
compose="$root/deploy/docker-compose.yml"
old_compose="$scratch/base/deploy/docker-compose.yml"
qualified_docker=0
cleanup() {
  if (( qualified_docker )); then
    docker rm -f srt-camd >/dev/null 2>&1 || true
    docker compose -p "$project" -f "$compose" down >/dev/null 2>&1 || true
  fi
  git -C "$root" worktree remove --force "$scratch/base" >/dev/null 2>&1 || true
}
trap cleanup EXIT

for name in srt-camd srt-cam{1..10}; do
  if docker container inspect "$name" >/dev/null 2>&1; then
    echo "Existing container $name. Use a disposable host." >&2
    exit 1
  fi
done
qualified_docker=1
git -C "$root" worktree add --detach "$scratch/base" "$base_commit"
mkdir "$state" "$config"
cp "$root/deploy/event-sheet.example.json" "$config/event-sheet.json"

old_camd=srt-camd:qualification-v4.0.0
candidate=$(git -C "$root" rev-parse --short=12 HEAD)
new_camd="srt-camd:qualification-$candidate"
new_engine="local-srt-engine:qualification-$candidate"
docker compose -p "$project" -f "$old_compose" build srt-cam1
docker build -f "$scratch/base/deploy/Dockerfile.camd" -t "$old_camd" "$scratch/base"
docker build -f "$root/deploy/Dockerfile.camd" -t "$new_camd" "$root"
SRT_CAM_ENGINE_IMAGE="$new_engine" docker compose -p "$project" -f "$compose" build srt-cam1
old_engine_id=$(docker image inspect --format '{{.Id}}' local-srt-engine:v4)
new_engine_id=$(docker image inspect --format '{{.Id}}' "$new_engine")
[[ "$old_engine_id" != "$new_engine_id" ]]
echo "Baseline engine: $old_engine_id"
echo "Candidate engine: $new_engine_id"

password_hash=$(docker run --rm "$new_camd" hash-password --password "qualification-only-password")
jq --arg hash "$password_hash" '
   .listen_addr = "127.0.0.1:18080" | .peers = [] | .previews = [] |
   .auth.password_hash = $hash | .auth.cookie_secure = false |
   .cluster_token = "qualification-only-cluster-token" |
   .auth.session_secret = "qualification-only-session-secret"
' "$root/deploy/config.example.json" > "$config/config.json"

start_camd() {
  docker rm -f srt-camd >/dev/null 2>&1 || true
  docker run -d --name srt-camd --network host \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$config:/etc/srt-cam" \
    -v "$state:/var/lib/srt-cam" "$1" --config /etc/srt-cam/config.json --events /etc/srt-cam/event-sheet.json
  local expected
  expected=$(docker image inspect --format '{{.Id}}' "$1")
  [[ $(docker inspect --format '{{.Image}}' srt-camd) == "$expected" ]]
  curl -fsS --connect-timeout 1 --max-time 3 --retry 15 --retry-connrefused --retry-delay 1 \
    http://127.0.0.1:18080/healthz >/dev/null
  echo "Control plane: $expected"
}

check_engines() {
  local expected=$1 version=$2 name stats channel
  for channel in {1..10}; do
    name="srt-cam$channel"
    [[ $(docker inspect --format '{{.Image}} {{.State.Status}}' "$name") == "$expected running" ]]
    stats=$(curl -fsS --connect-timeout 1 --max-time 3 --retry 10 --retry-connrefused --retry-delay 1 \
      "http://127.0.0.1:$((28000+channel))/v1/stats")
    jq -e --arg expected "$version" --arg channel "$name" \
      '.engine_version == $expected and .channel_id == $channel' <<< "$stats" >/dev/null
  done
}

send_media() {
  local phase=$1 receiver
  timeout 25 ffmpeg -nostdin -hide_banner -loglevel error \
    -i 'srt://127.0.0.1:21001?mode=caller&transtype=live' -t 2 -c copy -y "$scratch/$phase.ts" &
  receiver=$!
  timeout 20 ffmpeg -nostdin -hide_banner -loglevel error -re \
    -f lavfi -i 'testsrc2=size=320x180:rate=25' -t 8 -c:v mpeg2video -b:v 900k \
    -f mpegts 'srt://127.0.0.1:20001?mode=caller&transtype=live&pkt_size=1316'
  wait "$receiver"
  test -s "$scratch/$phase.ts"
  ffprobe -v error -select_streams v:0 -show_entries stream=codec_name \
    -of csv=p=0 "$scratch/$phase.ts" | grep -F mpeg2video
}

docker compose -p "$project" -f "$old_compose" up -d --no-build --pull never
start_camd "$old_camd"
check_engines "$old_engine_id" srt-engine/4.0.0
send_media baseline
bash "$root/scripts/backup-deployment.sh" "$old_compose" "$config" "$state/telemetry.db" "$scratch/backup"
. "$scratch/backup/images.env"
[[ "$ENGINE_IMAGE_ID" == "$old_engine_id" ]]
old_count=$(sqlite3 "$scratch/backup/telemetry.db" 'SELECT COUNT(*) FROM channel_samples;')
(( old_count > 0 ))

start_camd "$new_camd"
check_engines "$old_engine_id" srt-engine/4.0.0
send_media new-control-old-engine
SRT_CAM_ENGINE_IMAGE="$new_engine" docker compose -p "$project" -f "$compose" up -d --no-build --pull never
check_engines "$new_engine_id" srt-engine/4.0.1
send_media upgraded

docker rm -f srt-camd
mv "$state" "$scratch/after-upgrade"
mkdir "$state"
cp "$scratch/backup/telemetry.db" "$state/"
cmp "$scratch/backup/config.json" "$config/config.json"
cmp "$scratch/backup/event-sheet.json" "$config/event-sheet.json"
[[ $(sqlite3 "$state/telemetry.db" 'SELECT COUNT(*) FROM channel_samples;') == "$old_count" ]]
docker image load -i "$scratch/backup/images.tar"
[[ $(docker image inspect --format '{{.Id}}' "$SRT_CAM_ENGINE_IMAGE") == "$ENGINE_IMAGE_ID" ]]
[[ $(docker image inspect --format '{{.Id}}' "$SRT_CAM_CAMD_IMAGE") == "$CAMD_IMAGE_ID" ]]
docker compose -p "$project" -f "$scratch/backup/compose.yml" -f "$scratch/backup/compose.rollback.yml" \
  up -d --no-build --pull never
check_engines "$old_engine_id" srt-engine/4.0.0
start_camd "$SRT_CAM_CAMD_IMAGE"
send_media rolled-back

start_camd "$new_camd"
SRT_CAM_ENGINE_IMAGE="$new_engine" docker compose -p "$project" -f "$compose" up -d --no-build --pull never
check_engines "$new_engine_id" srt-engine/4.0.1
send_media upgraded-again
docker rm -f srt-camd
[[ $(sqlite3 "$state/telemetry.db" 'PRAGMA quick_check;') == ok ]]
[[ $(sqlite3 "$state/telemetry.db" 'SELECT COUNT(*) FROM channel_samples;') -gt "$old_count" ]]
echo "V4.0.0 → candidate → V4.0.0 → candidate completed"
