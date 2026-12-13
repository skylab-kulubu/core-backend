FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /out/stubs .

FROM alpine:3
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 stub
COPY --from=build /out/stubs /usr/local/bin/stubs
USER stub
ENTRYPOINT ["/usr/local/bin/stubs"]
