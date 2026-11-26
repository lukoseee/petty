# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/petty ./cmd/server

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home /data petty \
 && mkdir -p /data && chown petty /data
COPY --from=build /out/petty /usr/local/bin/petty
USER petty
ENV DATA_DIR=/data HTTP_ADDR=:8787
EXPOSE 8787
ENTRYPOINT ["petty"]
CMD ["--mode=all"]
