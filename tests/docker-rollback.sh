#!/usr/bin/env bash
# Run only against a disposable Linux Docker host with the ten SRT-CAM ports free.
set -euo pipefail

base_commit=${1:?Provide the exact V4.0.0 commit to qualify against}
compat_commit=${2:?Provide the exact V4.0.1 commit for mixed-version qualification}
root=$(git rev-parse --show-toplevel)
scratch=$(mktemp -d)
project="srt-cam-qualification"
state="$scratch/state"
config="$scratch/config"
compose="$root/deploy/docker-compose.yml"
old_compose="$scratch/base/deploy/docker-compose.yml"
qualified_docker=0
stats_blocked=0
media_pids=()
cleanup() {
  if (( stats_blocked )); then
    sudo iptables -w -D OUTPUT -o lo -p tcp --dport 28001 -j REJECT || true
  fi
  for pid in "${media_pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  if (( qualified_docker )); then
    docker rm -f srt-camd >/dev/null 2>&1 || true
    docker compose -p "$project" -f "$compose" down >/dev/null 2>&1 || true
  fi
  git -C "$root" worktree remove --force "$scratch/base" >/dev/null 2>&1 || true
  git -C "$root" worktree remove --force "$scratch/compat" >/dev/null 2>&1 || true
  git -C "$root" worktree remove --force "$scratch/compare" >/dev/null 2>&1 || true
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
git -C "$root" worktree add --detach "$scratch/compat" "$compat_commit"
mkdir "$state" "$config"
cp "$root/deploy/event-sheet.example.json" "$config/event-sheet.json"

old_camd=srt-camd:qualification-v4.0.0
candidate=$(git -C "$root" rev-parse --short=12 HEAD)
new_camd="srt-camd:qualification-$candidate"
new_engine="local-srt-engine:qualification-$candidate"
compat_engine=local-srt-engine:qualification-v4.0.1
docker compose -p "$project" -f "$old_compose" build srt-cam1
docker build -f "$scratch/base/deploy/Dockerfile.camd" -t "$old_camd" "$scratch/base"
docker build -f "$root/deploy/Dockerfile.camd" -t "$new_camd" "$root"
SRT_CAM_ENGINE_IMAGE="$new_engine" docker compose -p "$project" -f "$compose" build srt-cam1
docker build -f "$scratch/compat/deploy/Dockerfile.engine" -t "$compat_engine" "$scratch/compat"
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

peer_channel() {
  curl -fsS --connect-timeout 1 --max-time 2 \
    -H 'Authorization: Bearer qualification-only-cluster-token' \
    http://127.0.0.1:18080/api/peer/live
}

wait_for_channel() {
  local query=$1
  for _ in {1..15}; do
    if peer_channel | jq -e ".channels[\"srt-cam1\"] | $query" >/dev/null; then return; fi
    sleep 1
  done
  peer_channel | jq '.channels["srt-cam1"]'
  return 1
}

check_telemetry_isolation() {
  local instance first size
  instance=$(curl -fsS http://127.0.0.1:28001/v1/stats | jq -er '.instance_id')
  timeout 40 ffmpeg -nostdin -hide_banner -loglevel error -probesize 32768 -analyzeduration 500000 \
    -i 'srt://127.0.0.1:21001?mode=caller&transtype=live' -t 28 -c copy -flush_packets 1 \
    -y "$scratch/telemetry-isolation.ts" &
  media_pids+=("$!")
  timeout 45 ffmpeg -nostdin -hide_banner -loglevel error -re \
    -f lavfi -i 'testsrc2=size=320x180:rate=25' -t 35 -c:v mpeg2video -b:v 900k \
    -f mpegts 'srt://127.0.0.1:20001?mode=caller&transtype=live&pkt_size=1316' &
  media_pids+=("$!")

  wait_for_channel '.src_connected and .dst_connected and .stats_status == "ok" and .src_mbps > 0.1 and .dst_mbps > 0.1'
  for _ in {1..10}; do
    [[ ! -s "$scratch/telemetry-isolation.ts" ]] || break
    sleep 1
  done
  test -s "$scratch/telemetry-isolation.ts"
  sudo iptables -w -I OUTPUT 1 -o lo -p tcp --dport 28001 -j REJECT
  stats_blocked=1
  if curl -fsS --max-time 1 http://127.0.0.1:28001/v1/stats; then
    echo "Statistics API remained reachable" >&2
    return 1
  fi
  wait_for_channel '.process_state == "running" and .stats_status == "unavailable" and .fault_code == "NO_NATIVE_STATS"'
  first=$(stat -c '%s' "$scratch/telemetry-isolation.ts")
  sleep 3
  size=$(stat -c '%s' "$scratch/telemetry-isolation.ts")
  (( first > 0 && size > first ))
  echo "While channel 1 stats were unavailable, receiver grew from $first to $size bytes"

  sudo iptables -w -D OUTPUT -o lo -p tcp --dport 28001 -j REJECT
  stats_blocked=0
  wait_for_channel '.src_connected and .dst_connected and .stats_status == "ok" and .dst_mbps > 0.1'
  first=$(stat -c '%s' "$scratch/telemetry-isolation.ts")
  start_camd "$new_camd"
  wait_for_channel '.src_connected and .dst_connected and .stats_status == "ok" and .dst_mbps > 0.1'
  size=$(stat -c '%s' "$scratch/telemetry-isolation.ts")
  (( size > first ))
  [[ $(curl -fsS http://127.0.0.1:28001/v1/stats | jq -er '.instance_id') == "$instance" ]]
  echo "While restarting the control plane, the same engine delivered at least $((size-first)) receiver bytes"
  wait "${media_pids[0]}"
  wait "${media_pids[1]}"
  media_pids=()
  ffprobe -v error -select_streams v:0 -show_entries stream=codec_name \
    -of csv=p=0 "$scratch/telemetry-isolation.ts" | grep -F mpeg2video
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
wait_for_channel '.engine_version == "srt-engine/4.0.0" and .stats_status == "ok" and .connection_totals == null and .queue_drop_classes == null'
SRT_CAM_ENGINE_IMAGE="$compat_engine" docker compose -p "$project" -f "$compose" up -d --no-build --pull never
check_engines "$(docker image inspect --format '{{.Id}}' "$compat_engine")" srt-engine/4.0.1
send_media new-control-v401-engine
wait_for_channel '.engine_version == "srt-engine/4.0.1" and .stats_status == "ok" and .app_conservation_known and .connection_totals == null and .queue_drop_classes == null'
SRT_CAM_ENGINE_IMAGE="$new_engine" docker compose -p "$project" -f "$compose" up -d --no-build --pull never
check_engines "$new_engine_id" srt-engine/4.0.2
send_media upgraded
wait_for_channel '.engine_version == "srt-engine/4.0.2" and .stats_status == "ok" and .connection_totals != null and .queue_drop_classes != null'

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
check_engines "$new_engine_id" srt-engine/4.0.2
send_media upgraded-again
check_telemetry_isolation
if [[ -n "${SRT_COMPARE_CONTROL_PLANE:-}" ]]; then
  comparison="srt-camd:qualification-v4.0.3"
  git -C "$root" worktree add --detach "$scratch/compare" "$SRT_COMPARE_CONTROL_PLANE"
  docker build -f "$scratch/compare/deploy/Dockerfile.camd" -t "$comparison" "$scratch/compare"
  export SRT_HISTORY_FIXTURE_END=$(($(date +%s) - 180))
  export SRT_HISTORY_BROWSER=1
  current_state=$state
  docker rm -f srt-camd
  mkdir "$scratch/v403-state"
  sqlite3 "$state/telemetry.db" ".backup '$scratch/v403-state/telemetry.db'"
  state="$scratch/v403-state"
  start_camd "$comparison"
  bash "$root/tests/history-resource.sh" "$state" "$config" "$SRT_HISTORY_RESOURCE_DIR/v403"
  state=$current_state
  start_camd "$new_camd"
  bash "$root/tests/history-resource.sh" "$state" "$config" "$SRT_HISTORY_RESOURCE_DIR/v404"
elif [[ -n "${SRT_HISTORY_RESOURCE_DIR:-}" ]]; then
  bash "$root/tests/history-resource.sh" "$state" "$config" "$SRT_HISTORY_RESOURCE_DIR"
fi
docker rm -f srt-camd
[[ $(sqlite3 "$state/telemetry.db" 'PRAGMA quick_check;') == ok ]]
[[ $(sqlite3 "$state/telemetry.db" 'SELECT COUNT(*) FROM channel_samples;') -gt "$old_count" ]]
echo "V4.0.0 → candidate → V4.0.0 → candidate completed"
