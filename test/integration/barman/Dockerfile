ARG POSTGRES_IMAGE=postgres@sha256:7e32e9833a6fb1c92c32552794cb6ed569d51b445a54907d35fc112ef39684db
FROM ${POSTGRES_IMAGE}

ARG POSTGRES_IMAGE
ARG POSTGRES_VERSION
ARG BARMAN_VERSION=3.19.1
ARG BARMAN_PACKAGE_VERSION=3.19.1-3.pgdg13+1
ARG PGDRILL_INTEGRATION_DEFINITION_SHA

LABEL org.pgdrill.integration.provider="barman" \
      org.pgdrill.integration.barman-version="${BARMAN_VERSION}" \
      org.pgdrill.integration.barman-package-version="${BARMAN_PACKAGE_VERSION}" \
      org.pgdrill.integration.postgresql-version="${POSTGRES_VERSION}" \
      org.pgdrill.integration.base-image="${POSTGRES_IMAGE}" \
      org.pgdrill.integration.definition-sha="${PGDRILL_INTEGRATION_DEFINITION_SHA}"

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        barman="${BARMAN_PACKAGE_VERSION}" \
        python3-barman="${BARMAN_PACKAGE_VERSION}" \
        rsync=3.4.1+ds1-5+deb13u4 \
    && rm -rf /var/lib/apt/lists/*
