#!/bin/sh
# End-to-end simulation of the Windows client against a server.
# Usage: scripts/simulate.sh http://host:port [finish|live] [map] [mode]
set -e
URL=${1:-http://localhost:8742}; WHAT=${2:-finish}; MAP=${3:-Ascent}; MODE=${4:-Competitive}
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
docker run --rm -u "$(id -u):$(id -g)" -v "$TMP":/out valrec-dev ffmpeg -hide_banner -loglevel error \
  -f lavfi -i "testsrc2=size=1280x720:rate=30:duration=40" \
  -f lavfi -i "sine=frequency=330:duration=40" -f lavfi -i "sine=frequency=990:duration=40,volume=0.3" \
  -map 0:v -map 1:a -map 2:a -c:v libx264 -preset ultrafast -g 30 -c:a aac \
  -f hls -hls_time 6 -hls_list_size 0 -hls_segment_filename /out/seg_%05d.ts /out/index.m3u8
ID=$(curl -fs -X POST "$URL/api/sessions" -d "{\"started_at\":\"$(date -Iseconds)\",\"map\":\"$MAP\",\"mode\":\"$MODE\"}" | sed 's/.*"id":"\([^"]*\)".*/\1/')
echo "session $ID"
n=0
grep -A1 EXTINF "$TMP/index.m3u8" | grep -v -- -- | paste - - | while read -r inf seg; do
  d=$(echo "$inf" | sed 's/#EXTINF:\([0-9.]*\),.*/\1/')
  curl -fs -X PUT -H "X-Duration: $d" --data-binary @"$TMP/$seg" "$URL/api/sessions/$ID/segments/$n" >/dev/null
  n=$((n+1))
done
a=0; e=0
for t in 6 12 18 24 30 36; do
  if [ $((t % 12)) -eq 0 ]; then e=$((e+1)); else a=$((a+1)); fi
  curl -fs -X POST "$URL/api/sessions/$ID/events" -d "{\"type\":\"round\",\"t\":$t,\"ally\":$a,\"enemy\":$e}" >/dev/null
done
if [ "$WHAT" = finish ]; then
  curl -fs -X POST "$URL/api/sessions/$ID/finish" -d "{\"ally\":$a,\"enemy\":$e}" >/dev/null
  echo "finished"
fi
