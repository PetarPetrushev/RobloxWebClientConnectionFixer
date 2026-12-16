# syntax=docker/dockerfile:1
FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/rbx-wt-relay ./cmd/relay

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/rbx-wt-relay /usr/local/bin/rbx-wt-relay
ENV LISTEN_ADDR=":8080"
EXPOSE 8080
USER nobody:nobody
ENTRYPOINT ["/usr/local/bin/rbx-wt-relay"]
