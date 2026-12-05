FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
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
