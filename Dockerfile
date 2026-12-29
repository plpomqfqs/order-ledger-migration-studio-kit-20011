FROM golang:1.23-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-mod=mod GOPROXY=off GOSUMDB=off
COPY workspace/go.mod ./go.mod
COPY workspace/ ./
RUN go vet ./... && go test ./... && go build -trimpath -ldflags="-s -w" -o /out/order-ledger ./cmd/server

FROM alpine:3.20 AS runtime
RUN addgroup -S ledger && adduser -S ledger -G ledger && mkdir -p /data && chown ledger:ledger /data
COPY --from=build /out/order-ledger /usr/local/bin/order-ledger
USER ledger
ENV PORT=8080 ORDER_LEDGER_DATA_FILE=/data/order-ledger.state
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/order-ledger"]
