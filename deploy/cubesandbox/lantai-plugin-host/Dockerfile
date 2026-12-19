FROM denoland/deno:2.9.3 AS deno-runtime
FROM cube-sandbox-cn.tencentcloudcr.com/cube-sandbox/sandbox-code:latest

COPY --from=deno-runtime /usr/bin/deno /usr/local/bin/deno

ENV DENO_NO_UPDATE_CHECK=1 \
    LANTAI_PLUGIN_PORT=25051 \
    LANTAI_PLUGIN_SOCKET=/run/lantai/plugin.sock \
    LANTAI_PLUGIN_ENTRY=/workspace/plugin.ts \
    LANTAI_TENANT_FILE=/workspace/.lantai/tenant_id \
    LANTAI_PLUGIN_TARGET=node

WORKDIR /opt/lantai
COPY sdk/typescript /opt/lantai/sdk/typescript
COPY proto/plugin/v1 /opt/lantai/proto/plugin/v1
COPY deploy/cubesandbox/lantai-plugin-host/tcp_bridge.ts /opt/lantai/tcp_bridge.ts
COPY deploy/cubesandbox/lantai-plugin-host/entrypoint.sh /usr/local/bin/lantai-plugin-host

RUN chmod 0755 /usr/local/bin/lantai-plugin-host \
    && mkdir -p /run/lantai /workspace \
    && deno cache \
      --config=/opt/lantai/sdk/typescript/deno.json \
      --lock=/opt/lantai/sdk/typescript/deno.lock \
      --frozen \
      /opt/lantai/sdk/typescript/host/main.ts \
    && deno cache --frozen /opt/lantai/tcp_bridge.ts

EXPOSE 49983 25051
ENTRYPOINT ["/usr/local/bin/lantai-plugin-host"]
