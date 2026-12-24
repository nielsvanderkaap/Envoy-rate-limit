#!/bin/sh
# Stops the container when the portal's configuration wasn't rendered or doesn't
# pass nginx -t. The image's template step only logs an error (for example when
# /etc/nginx/conf.d isn't writable), and nginx would then start without the portal.
set -e
for f in /etc/nginx/conf.d/portal.conf /etc/nginx/conf.d/portal/security-headers.conf; do
    [ -s "$f" ] || { echo "portal: $f was not rendered: is /etc/nginx/conf.d writable?" >&2; exit 1; }
done
nginx -t -q
