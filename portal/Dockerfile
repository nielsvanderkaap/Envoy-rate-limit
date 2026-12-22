# The portal: a React single-page app served by nginx, which also proxies the
# gateway's management API on the same origin. Runs as an unprivileged user on port
# 8080 and works on a read-only file system (writable /tmp and /etc/nginx/conf.d).
# Settings: see nginx/16-portal-config.envsh. Pin both images in production.
ARG NODE_IMAGE=node:24-alpine
ARG NGINX_IMAGE=nginxinc/nginx-unprivileged:alpine

FROM ${NODE_IMAGE} AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY index.html tsconfig.json vite.config.ts ./
COPY public ./public
COPY src ./src
RUN npm run build

FROM ${NGINX_IMAGE}
# Templates are rendered with these variables only. The local resolvers are the DNS
# servers from /etc/resolv.conf, for proxy_pass to the gateway.
ENV NGINX_ENVSUBST_FILTER="^(PORTAL_|NGINX_LOCAL_RESOLVERS$)" \
    NGINX_ENTRYPOINT_LOCAL_RESOLVERS=1
USER root
RUN rm -f /etc/nginx/conf.d/default.conf
COPY nginx/portal.conf.template /etc/nginx/templates/portal.conf.template
COPY nginx/security-headers.conf.template /etc/nginx/templates/portal/security-headers.conf.template
COPY nginx/api-proxy.conf /etc/nginx/portal/api-proxy.conf
COPY --chmod=0755 nginx/16-portal-config.envsh /docker-entrypoint.d/16-portal-config.envsh
COPY --chmod=0755 nginx/25-portal-verify.sh /docker-entrypoint.d/25-portal-verify.sh
COPY --from=build /app/dist /usr/share/nginx/html
USER 101
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
