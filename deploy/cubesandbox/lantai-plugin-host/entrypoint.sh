#!/bin/sh
set -eu

port=${LANTAI_PLUGIN_PORT:-25051}
socket=${LANTAI_PLUGIN_SOCKET:-/run/lantai/plugin.sock}
entry=${LANTAI_PLUGIN_ENTRY:-/workspace/plugin.ts}
target=${LANTAI_PLUGIN_TARGET:-node}
tenant_file=${LANTAI_TENANT_FILE:-/workspace/.lantai/tenant_id}

mkdir -p "$(dirname "$socket")" "$(dirname "$entry")"
mkdir -p "$(dirname "$tenant_file")"
rm -f "$socket"

envid_log=${ENVD_LOG_FILE:-/var/log/envd.log}
envid_log_dir=${envid_log%/*}
if [ -n "$envid_log_dir" ]; then
  mkdir -p "$envid_log_dir"
fi
/usr/bin/envd -isnotfc -port "${ENVD_PORT:-49983}" >>"$envid_log" 2>&1 &
envd_pid=$!

deno run \
  --no-check \
  --frozen \
  --cached-only \
  --no-prompt \
  --allow-env=LANTAI_PLUGIN_PORT,LANTAI_PLUGIN_SOCKET \
  --allow-read="${socket}" \
  --allow-write="${socket}" \
  --allow-net=0.0.0.0:${port},unix:${socket} \
  /opt/lantai/tcp_bridge.ts &
bridge_pid=$!

cleanup() {
  kill "$bridge_pid" 2>/dev/null || true
  kill "$envd_pid" 2>/dev/null || true
  rm -f "$socket"
}
trap cleanup INT TERM EXIT

tenant=${LANTAI_TENANT_ID-}
while [ "$tenant" = "" ] || [ ! -f "$entry" ]; do
  if [ "$tenant" = "" ] && [ -r "$tenant_file" ]; then
    tenant=$(cat "$tenant_file")
  fi
  sleep 0.1
done

exec deno run \
  --no-check \
  --frozen \
  --cached-only \
  --no-prompt \
    --allow-env \
  --unstable-worker-options \
  --config=/opt/lantai/sdk/typescript/deno.json \
      --allow-read=/opt/lantai/sdk/typescript,/opt/lantai/proto,"$(dirname "$entry")","$(dirname "$socket")" \
  --allow-write="$(dirname "$socket")" \
  --allow-net="unix:${socket}" \
  /opt/lantai/sdk/typescript/host/main.ts \
  "$socket" \
  "$tenant" \
  "$target" \
  "$entry"
