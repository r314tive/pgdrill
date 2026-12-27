ARG POSTGRES_IMAGE=postgres@sha256:7e32e9833a6fb1c92c32552794cb6ed569d51b445a54907d35fc112ef39684db
FROM ${POSTGRES_IMAGE}

ARG POSTGRES_IMAGE
ARG POSTGRES_VERSION
ARG PGBACKREST_VERSION=2.59.0
ARG PGBACKREST_PACKAGE_VERSION=2.59.0-1.pgdg13+1
ARG PGDRILL_INTEGRATION_DEFINITION_SHA

LABEL org.pgdrill.integration.provider="pgbackrest" \
      org.pgdrill.integration.pgbackrest-version="${PGBACKREST_VERSION}" \
      org.pgdrill.integration.pgbackrest-package-version="${PGBACKREST_PACKAGE_VERSION}" \
      org.pgdrill.integration.postgresql-version="${POSTGRES_VERSION}" \
      org.pgdrill.integration.base-image="${POSTGRES_IMAGE}" \
      org.pgdrill.integration.definition-sha="${PGDRILL_INTEGRATION_DEFINITION_SHA}"

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        pgbackrest="${PGBACKREST_PACKAGE_VERSION}" \
    && rm -rf /var/lib/apt/lists/*
