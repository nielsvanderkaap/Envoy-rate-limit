#!/usr/bin/env bash
# Runs Envoy and the Envoy rate limit server in one container.
#
# The rate limit server listens on 127.0.0.1 only, so just this Envoy reaches it.
# If either process exits, the other is stopped and the container exits with the
# first one's status, so the orchestrator restarts the pair. SIGTERM / SIGINT are
# passed on to both.
set -u

su-exec envoy /usr/local/bin/ratelimit &
ratelimit=$!

# The image's own entrypoint: drops Envoy to the envoy user, honours $loglevel.
/docker-entrypoint.sh "$@" &
envoy=$!

stop() { kill -TERM "$ratelimit" "$envoy" 2>/dev/null; }
requested=0
trap 'requested=1; stop' TERM INT

wait -n "$ratelimit" "$envoy"
status=$?
if [ "$requested" = 1 ]; then
  # A requested stop (docker stop) is not a failure.
  wait
  exit 0
fi
if kill -0 "$ratelimit" 2>/dev/null && ! kill -0 "$envoy" 2>/dev/null; then
  echo "start.sh: envoy exited ($status), stopping the rate limit server" >&2
elif kill -0 "$envoy" 2>/dev/null && ! kill -0 "$ratelimit" 2>/dev/null; then
  echo "start.sh: rate limit server exited ($status), stopping envoy" >&2
fi
stop
wait
exit "$status"
