FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /scriberr ./cmd/scriberr

FROM alpine:3.23
RUN apk add --no-cache ffmpeg ca-certificates \
    && addgroup -g 10001 scriberr && adduser -D -H -u 10001 -G scriberr scriberr \
    && mkdir /data && chown scriberr:scriberr /data
COPY --from=build /scriberr /usr/local/bin/scriberr
USER 10001:10001
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["scriberr"]
CMD ["serve", "--data-dir", "/data", "--listen", "0.0.0.0:8080"]
