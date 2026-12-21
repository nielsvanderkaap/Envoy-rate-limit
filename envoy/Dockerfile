# Envoy plus the stock Envoy rate limit server (envoyproxy/ratelimit) in one image.
# Envoy reaches the rate limit server on 127.0.0.1:8081; it counts in Redis
# (REDIS_URL) and takes the limits from the requests, as overrides set by
# gateway-service. envoy.yaml is mounted at /etc/envoy/envoy.yaml at run time.

# Pin both to a version or digest in production. The rate limit server needs
# per-descriptor hits_addend (merged December 2024); Envoy needs sse_to_metadata.
ARG RATELIMIT_IMAGE=envoyproxy/ratelimit:master
ARG ENVOY_IMAGE=envoyproxy/envoy:dev

FROM ${RATELIMIT_IMAGE} AS ratelimit

FROM ${ENVOY_IMAGE}
# Statically linked Go binary.
COPY --from=ratelimit /bin/ratelimit /usr/local/bin/ratelimit
# Only declares the domain; the limits themselves come from Envoy.
COPY ratelimit/llm.yaml /etc/ratelimit/runtime/config/llm.yaml
COPY --chmod=755 start.sh /usr/local/bin/start.sh

ENV RUNTIME_ROOT=/etc/ratelimit \
    RUNTIME_SUBDIRECTORY=runtime \
    RUNTIME_WATCH_ROOT=false \
    # MONTH = calendar month (resets on the 1st, 00:00 UTC). Without it MONTH is a
    # rolling 30-day window aligned to the Unix epoch.
    USE_CALENDAR_MONTH_RATE_LIMIT=true \
    USE_STATSD=false \
    REDIS_SOCKET_TYPE=tcp \
    # Loopback only: gRPC for Envoy, plus the server's HTTP and debug ports.
    GRPC_HOST=127.0.0.1 GRPC_PORT=8081 \
    HOST=127.0.0.1 PORT=8080 \
    DEBUG_HOST=127.0.0.1 DEBUG_PORT=6070

ENTRYPOINT ["/usr/local/bin/start.sh"]
CMD ["envoy", "-c", "/etc/envoy/envoy.yaml"]
