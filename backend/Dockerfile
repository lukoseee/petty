# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/unicloud ./cmd/server

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home /data unicloud \
 && mkdir -p /data && chown unicloud /data
COPY --from=build /out/unicloud /usr/local/bin/unicloud
USER unicloud
ENV DATA_DIR=/data HTTP_ADDR=:8787
EXPOSE 8787
ENTRYPOINT ["unicloud"]
CMD ["--mode=all"]
