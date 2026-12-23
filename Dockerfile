# Multi-stage build for the three Halyard binaries.
FROM golang:1.27 AS build
WORKDIR /src
COPY . .
ENV CGO_ENABLED=0
RUN mkdir /out && go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# Runtime image: the nodes shell out to the upstream git binary.
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends git curl ca-certificates \
 && apt-get clean \
 && useradd --create-home --uid 10001 halyard \
 && mkdir /data && chown halyard /data
COPY --from=build /out/gateway /out/storage-node /out/coordinator /usr/local/bin/
USER halyard
WORKDIR /data
# Pick the binary with the compose `command` (gateway, storage-node or coordinator).
CMD ["gateway"]
