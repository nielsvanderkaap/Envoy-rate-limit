# Init job for Azure: prepares Azure Database for PostgreSQL for llm-access.
# Runs the scripts in init.d/ in order (see run.sh). Build from the repository
# root, so the llm-access migrations are in the build context:
#   docker build -f db-init/Dockerfile -t db-init .
FROM postgres:17-alpine

RUN apk add --no-cache ca-certificates curl jq

COPY --chmod=755 db-init/run.sh /usr/local/bin/db-init
COPY --chmod=755 db-init/init.d/ /db-init/init.d/
COPY llm-access/migrations/ /db-init/migrations/

USER postgres
ENTRYPOINT ["/usr/local/bin/db-init"]
