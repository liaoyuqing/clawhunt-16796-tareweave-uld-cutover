# syntax=docker/dockerfile:1
FROM golang:1.23-bookworm@sha256:167053a2bb901972bf2c1611f8f52c44d5fe7e762e5cab213708d82c421614db

RUN sed -i 's|http://deb.debian.org|https://mirrors.aliyun.com|g; s|http://security.debian.org|https://mirrors.aliyun.com|g' /etc/apt/sources.list.d/debian.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends postgresql-client curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY pg/init /pg-init
COPY app/src /app/src
COPY app/bin /app/bin

RUN cd /app/src \
    && go build -mod=vendor -o /app/bin/acceptd ./cmd/acceptd \
    && go build -mod=vendor -o /app/bin/plannerd ./cmd/plannerd \
    && go build -mod=vendor -o /app/bin/bridged ./cmd/bridged \
    && chmod +x /app/bin/*.sh \
    && useradd -u 10001 -m solver \
    && mkdir -p /app/logs /app/run \
    && chown -R solver:solver /app /home/solver

USER solver
ENV HOME=/home/solver GOCACHE=/home/solver/.cache/go-build GOTOOLCHAIN=local GOFLAGS=-mod=vendor
EXPOSE 8081 8082 8083
CMD ["bash", "/app/bin/services.sh", "start-and-wait"]
