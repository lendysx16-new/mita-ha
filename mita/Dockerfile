FROM golang:1.25-bookworm AS helper-builder
WORKDIR /src
COPY helper/go.mod helper/go.sum ./
RUN go mod download && go mod verify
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
      amd64) asset="linux-amd64"; checksum="55ba1037d4874b898ea6f18bca10015a1590fa846906c16f9913d558f70e13f5" ;; \
      arm64) asset="aarch64-3.10"; checksum="1337f18027dbedda20cf8f5d476e880adab4b49d7744a422000f85becacc8df0" ;; \
      *) echo "Unsupported awgm-box architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
    && curl -fL --retry 3 -o /tmp/awgm-box \
       "https://github.com/hoaxisr/awgm-box/releases/download/52/awgm-box-52-${asset}" \
    && echo "${checksum}  /tmp/awgm-box" | sha256sum -c - \
    && install -m 0755 /tmp/awgm-box /usr/local/bin/awgm-box

FROM debian:bookworm-slim AS awgm-box-runtime
COPY --from=awgm-box-downloader /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=awgm-box-downloader /usr/local/bin/awgm-box /usr/local/bin/awgm-box
ENTRYPOINT ["/usr/local/bin/awgm-box"]

FROM debian:bookworm-slim AS native-runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=awgm-box-downloader /usr/local/bin/awgm-box /usr/local/bin/awgm-box
COPY --from=helper-builder /out/mita-helper /usr/local/bin/mita-helper
COPY subscription.html /app/subscription.html
COPY web/ /app/web/
COPY clients.json /app/clients.json

HEALTHCHECK --interval=5s --timeout=2s --start-period=30s --retries=12 \
    CMD ["/usr/local/bin/mita-helper", "healthcheck"]
CMD ["/usr/local/bin/mita-helper", "serve-backend"]
