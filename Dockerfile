FROM golang:1.26.12-bookworm AS backend

ENV CGO_ENABLED=0
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
# Embed the release history in the binary alongside the version (ISSUE-289).
COPY changelog.go CHANGELOG.md ./
COPY cmd/ ./cmd/
COPY engine/ ./engine/
COPY imagecache/ ./imagecache/
COPY internal/ ./internal/
COPY queue/ ./queue/
COPY db/ ./db/
# The version comes from internal/version/VERSION embedded in the binary; no
# -X override, so a renamed or missing build argument cannot change it (ISSUE-111).
RUN go build -trimpath -ldflags "-s -w" -o /tunetrail ./cmd/api
# Prepare permissions in the build stage; the final image receives only one assets layer.
COPY assets/ /distribution-assets/
RUN find /distribution-assets -type d -exec chmod 0555 {} + && find /distribution-assets -type f -exec chmod 0444 {} +

# Pinned Alpine base (ISSUE-365). The image keeps running as root on purpose: a non-root
# USER would stop every existing volume created by root from starting.
FROM alpine:3.25.0 AS final

WORKDIR /app
# Only the CA bundle: time zones are embedded in the binary (time/tzdata), the healthcheck
# is the binary itself, and CGO is off, so musl is never used for DNS or TLS.
RUN apk add --no-cache ca-certificates
COPY --from=backend /tunetrail ./tunetrail
COPY --from=backend --chown=0:0 /distribution-assets/ ./assets/
COPY langs/ ./langs/
# Image label only; kept in sync with VERSION by scripts/version.py.
ARG TUNETRAIL_VERSION=0.0.236
LABEL org.opencontainers.image.title="TuneTrail" \
      org.opencontainers.image.description="ListenBrainz-compatible scrobbling with simple public listening profiles" \
      org.opencontainers.image.source="https://github.com/ebrgr/TuneTrail" \
      org.opencontainers.image.version=$TUNETRAIL_VERSION
# Keep data directory, bind address and port configurable at runtime.
# Defaults are /etc/tunetrail, all interfaces and port 4110.
ENV TUNETRAIL_LANGS_DIR=/app/langs TUNETRAIL_WEB_DIR=/app/assets
EXPOSE 4110
# The probe is the server binary itself, so it follows the configured bind
# address and port (ISSUE-320).
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD ["/app/tunetrail", "healthcheck"]
ENTRYPOINT ["./tunetrail"]
