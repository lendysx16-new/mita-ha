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
COPY upstream/client-ips.patch /tmp/client-ips.patch
COPY upstream/mieru-router-identity.patch /tmp/mieru-router-identity.patch
COPY upstream/mieru_router_identity.go upstream/mieru_router_identity_test.go pkg/socks5/
COPY upstream/traffic_history.go upstream/traffic_history_test.go upstream/client_ips.go upstream/client_ips_test.go pkg/cli/
RUN patch --batch --fuzz=0 -p1 < /tmp/mieru-router-identity.patch \
    && patch --batch --fuzz=0 -p1 < /tmp/client-ips.patch \
    && patch --batch --fuzz=0 -p1 < /tmp/traffic-history.patch \
    && protoc -I pkg --go_out=pkg/appctl --go_opt=module=github.com/enfein/mieru/v3/pkg/appctl \
         pkg/appctl/proto/base.proto pkg/appctl/proto/misc.proto \
    && go test ./pkg/cli -run 'TestWriteUserTrafficHistory|TestWriteConnectionIPs' \
    && go test ./pkg/socks5 -run TestDomainRouterCredential \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mita ./cmd/mita

FROM golang:1.25-bookworm AS helper-builder
WORKDIR /src
COPY helper/ ./
RUN go vet ./... \
    && go test ./... \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mita-helper .

FROM golang:1.26-bookworm AS awgm-box-builder
WORKDIR /src
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl patch \
    && rm -rf /var/lib/apt/lists/*
RUN curl -fL --retry 3 -o /tmp/awgm.tar.gz \
      https://codeload.github.com/hoaxisr/awgm-box/tar.gz/13814d1f9c7776912746ecaebc10b578e601bcb2 \
    && tar -xzf /tmp/awgm.tar.gz --strip-components=1 \
    && rm /tmp/awgm.tar.gz
COPY upstream/awgm-router-auth.patch /tmp/awgm-router-auth.patch
COPY upstream/awgm-domain-traffic.patch /tmp/awgm-domain-traffic.patch
COPY upstream/awgm-auth-redaction.patch /tmp/awgm-auth-redaction.patch
COPY upstream/awgm_router_auth_test.go /tmp/awgm_router_auth_test.go
COPY upstream/domain_collector.go upstream/awgm_domain_traffic.go upstream/awgm_domain_traffic_test.go route/
RUN go mod vendor \
    && patch --batch --fuzz=0 -p1 < /tmp/awgm-router-auth.patch \
    && patch --batch --fuzz=0 -p1 < /tmp/awgm-domain-traffic.patch \
    && patch --batch --fuzz=0 -p1 < /tmp/awgm-auth-redaction.patch \
    && cp /tmp/awgm_router_auth_test.go vendor/github.com/sagernet/sing/common/auth/mita_router_auth_test.go \
    && go test -mod=vendor github.com/sagernet/sing/common/auth -run TestMitaRouterAuth \
    && CGO_ENABLED=0 go test -mod=vendor -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_awg,with_purego" ./route -run TestMitaDomain \
    && CGO_ENABLED=0 go build -mod=vendor -trimpath -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_awg,with_purego" -ldflags="-s -w" -o /out/awgm-box ./cmd/sing-box

FROM debian:bookworm-slim AS awgm-box-runtime
COPY --from=awgm-box-builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=awgm-box-builder /out/awgm-box /usr/local/bin/awgm-box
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
COPY --from=awgm-box-builder /out/awgm-box /usr/local/bin/awgm-box
COPY --from=helper-builder /out/mita-helper /usr/local/bin/mita-helper
COPY subscription.html /app/subscription.html
COPY web/ /app/web/
COPY clients.json /app/clients.json

HEALTHCHECK --interval=5s --timeout=2s --start-period=30s --retries=12 \
    CMD ["/usr/local/bin/mita-helper", "healthcheck"]
CMD ["/usr/local/bin/mita-helper", "serve-backend"]
