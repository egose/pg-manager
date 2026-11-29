FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build

WORKDIR /src
ARG VERSION=0.1.0
ARG REVISION=unknown

COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X github.com/egose/pg-manager/internal/version.Version=${VERSION} -X github.com/egose/pg-manager/internal/version.Revision=${REVISION}" \
    -o /out/pg-manager ./cmd/pg-manager

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
ARG VERSION=0.1.0
ARG REVISION=unknown

LABEL org.opencontainers.image.title="pg-manager" \
      org.opencontainers.image.description="API-first web manager for Crunchy PGO PostgresCluster resources" \
      org.opencontainers.image.source="https://github.com/egose/pg-manager" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.licenses="Apache-2.0"

RUN apk --no-cache add ca-certificates \
    && addgroup -S -g 1000 pg-manager \
    && adduser -D -u 1000 -G pg-manager pg-manager \
    && mkdir -p /var/lib/pg-manager \
    && chown pg-manager:pg-manager /var/lib/pg-manager \
    && chmod 0700 /var/lib/pg-manager
COPY --from=build /out/pg-manager /usr/local/bin/pg-manager

USER 1000:1000
WORKDIR /home/pg-manager
EXPOSE 8080
ENV PGMANAGER__LISTEN_ADDRESS=:8080
ENTRYPOINT ["/usr/local/bin/pg-manager"]
