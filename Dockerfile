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

FROM alpine:latest
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=builder /out/core-backend .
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
