# Built for linux/amd64 and linux/arm64 (ADR 0103): the builder runs on the build machine's platform
# and Go cross-compiles for the target's.
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
ARG TARGETOS TARGETARCH
RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /out/core-backend ./cmd/core-backend

# Pinned by tag and digest (Dependabot's docker updates move both). It runs as
# a non-root user (10001) that owns nothing in the image: core writes nothing
# to disk (multipart spill, if any, goes to /tmp). Files mounted into the
# container (the access gate's Redis client certificate and key, the RabbitMQ
# CA) must be readable by uid 10001.
FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -H -u 10001 -s /sbin/nologin core
WORKDIR /app
COPY --from=builder /out/core-backend .
USER 10001:10001
EXPOSE 8080
ENV PORT=8080
# The container's health check is core's readiness, asked by the binary
# itself (no curl or wget needed): GET /v1/ready?gate=skip answers 204 once
# core listens (migrations done) while its database answers and it is not
# shutting down; the access gate's Redis is left out
# (docs/health-and-shutdown.md). Swarm routes to a task only once it is
# healthy, so a start-first deploy moves traffic over when the new task can
# serve. start-period covers startup (migrations, the
# Keycloak role checks, the access gate's reconciliation); 6 retries 10 s
# apart let a database restart pass without a restart of core. A Health
# Check set on the Dokploy service replaces this one.
HEALTHCHECK --interval=10s --timeout=5s --start-period=120s --start-interval=2s --retries=6 \
  CMD ["/app/core-backend", "healthcheck"]
CMD ["./core-backend"]
