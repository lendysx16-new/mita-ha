FROM golang:1.25-bookworm AS mita-routed-builder
WORKDIR /src
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl patch protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*
RUN for attempt in 1 2 3 4 5; do \
      go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.34.2 && exit 0; \
      echo "protoc-gen-go install failed (attempt ${attempt}), retrying" >&2; sleep $((attempt * 5)); \
    done; exit 1
RUN curl -fL --retry 3 -o /tmp/mieru.tar.gz \
      https://codeload.github.com/enfein/mieru/tar.gz/9812207bb8aefc3dd4dcc6a5ce268bf5e28b6c54 \
    && tar -xzf /tmp/mieru.tar.gz --strip-components=1 \
    && rm /tmp/mieru.tar.gz
RUN for attempt in 1 2 3 4 5; do \
      go mod download && go mod verify && exit 0; \
      echo "go mod download failed (attempt ${attempt}), retrying" >&2; sleep $((attempt * 5)); \
    done; exit 1
COPY upstream/traffic-history.patch /tmp/traffic-history.patch
COPY upstream/domain-traffic.patch /tmp/domain-traffic.patch
COPY upstream/domain_collector.go upstream/domain_traffic.go upstream/domain_traffic_test.go pkg/socks5/
COPY upstream/traffic_history.go upstream/traffic_history_test.go pkg/cli/
RUN patch --batch --fuzz=0 -p1 < /tmp/domain-traffic.patch \
    && patch --batch --fuzz=0 -p1 < /tmp/traffic-history.patch \
    && protoc -I pkg --go_out=pkg/appctl --go_opt=module=github.com/enfein/mieru/v3/pkg/appctl \
         pkg/appctl/proto/base.proto \
    && go test ./pkg/cli -run TestWriteUserTrafficHistory \
    && go test ./pkg/socks5 -run TestDomainTraffic \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mita ./cmd/mita

FROM golang:1.26-bookworm AS hysteria-builder
WORKDIR /src
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl patch \
    && rm -rf /var/lib/apt/lists/*
RUN curl -fL --retry 3 -o /tmp/hysteria.tar.gz \
      https://codeload.github.com/HyNetworks/hysteria/tar.gz/refs/tags/app/v2.14.0 \
    && tar -xzf /tmp/hysteria.tar.gz --strip-components=1 \
    && rm /tmp/hysteria.tar.gz
COPY upstream/hysteria-domain-traffic.patch /tmp/hysteria-domain-traffic.patch
COPY upstream/domain_collector.go /tmp/domain_collector.go
COPY upstream/hysteria_domain_traffic.go core/server/domain_traffic.go
COPY upstream/hysteria_domain_traffic_test.go core/server/domain_traffic_test.go
RUN sed '1s/package socks5/package server/' /tmp/domain_collector.go > core/server/domain_collector.go \
    && patch --batch --fuzz=0 -p1 < /tmp/hysteria-domain-traffic.patch \
    && cd core && go test ./server -run TestDomainTraffic
RUN cd app && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/hysteria .

FROM tobyxdd/hysteria:v2.14.0 AS hysteria-runtime
COPY --from=hysteria-builder /out/hysteria /usr/local/bin/hysteria

FROM golang:1.25-bookworm AS helper-builder
WORKDIR /src
COPY helper/ ./
RUN go vet ./... \
    && go test ./... \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mita-helper .

FROM debian:bookworm-slim AS awgm-box-downloader
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
ARG TARGETARCH
RUN case "${TARGETARCH}" in \
      amd64) asset="linux-amd64"; checksum="98a488249c6fba17312a301160b0dcf75485f8a858b7146d269e8fe1a3860580" ;; \
      arm64) asset="aarch64-3.10"; checksum="77fd534384bba1e8cc02d12d060c6d16fe49c492e78a887472d587de7d5ddd80" ;; \
      *) echo "Unsupported awgm-box architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
    && curl -fL --retry 3 -o /tmp/awgm-box \
       "https://github.com/hoaxisr/awgm-box/releases/download/48/awgm-box-48-${asset}" \
    && echo "${checksum}  /tmp/awgm-box" | sha256sum -c - \
    && install -m 0755 /tmp/awgm-box /usr/local/bin/awgm-box

FROM debian:bookworm-slim AS awgm-box-runtime
COPY --from=awgm-box-downloader /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=awgm-box-downloader /usr/local/bin/awgm-box /usr/local/bin/awgm-box
ENTRYPOINT ["/usr/local/bin/awgm-box"]

FROM debian:bookworm-slim AS mita-runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=mita-routed-builder /out/mita /usr/bin/mita
COPY --from=helper-builder /out/mita-helper /usr/local/bin/mita-helper
CMD ["/usr/local/bin/mita-helper", "serve-mieru"]

FROM debian:bookworm-slim AS native-runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=mita-routed-builder /out/mita /usr/bin/mita
COPY --from=awgm-box-downloader /usr/local/bin/awgm-box /usr/local/bin/awgm-box
COPY --from=helper-builder /out/mita-helper /usr/local/bin/mita-helper
COPY subscription.html /app/subscription.html
COPY web/ /app/web/
COPY clients.json /app/clients.json

HEALTHCHECK --interval=5s --timeout=2s --start-period=30s --retries=12 \
    CMD ["/usr/local/bin/mita-helper", "healthcheck"]
CMD ["/usr/local/bin/mita-helper", "serve-backend"]
