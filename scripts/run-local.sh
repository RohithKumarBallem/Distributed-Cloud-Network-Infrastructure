#!/usr/bin/env bash
# Start the whole data path on localhost without Docker:
#   backends :9001-9004  ->  edge :8080  ->  (optional) nginx :8000, dnsd :5300
set -euo pipefail
cd "$(dirname "$0")/.."
BIN=${BIN:-bin}
tmp=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$tmp"' EXIT

for spec in web1:9001 web2:9002 api1:9003 api2:9004; do
  "$BIN/backend" -listen "127.0.0.1:${spec#*:}" -name "${spec%%:*}" &
done

# Rewrite the container hostnames in the example config to localhost ports.
sed -e 's#http://backend-web1:9000#http://127.0.0.1:9001#' -e 's#http://backend-web2:9000#http://127.0.0.1:9002#' \
    -e 's#http://backend-api1:9000#http://127.0.0.1:9003#' -e 's#http://backend-api2:9000#http://127.0.0.1:9004#' \
    configs/edge.json > "$tmp/edge.json"
sed -e 's#backend-web1:9000#127.0.0.1:9001#' -e 's#backend-web2:9000#127.0.0.1:9002#' \
    -e 's#backend-api2:9000#127.0.0.1:9004#' configs/zone.json > "$tmp/zone.json"

"$BIN/edge" -config "$tmp/edge.json" &
"$BIN/dnsd" -zone "$tmp/zone.json" -listen 127.0.0.1:5300 &
echo "edge on :8080, dns on :5300 (try: curl localhost:8080/api/x ; dig @127.0.0.1 -p 5300 web.svc.internal)"
wait
