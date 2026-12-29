FROM golang:1.23-alpine
WORKDIR /app
ENV CGO_ENABLED=0 \
    GOFLAGS=-mod=mod \
    GOPROXY=off \
    GOSUMDB=off \
    PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
RUN addgroup -S ledger \
    && adduser -S ledger -G ledger \
    && mkdir -p /data /tmp/go-cache /tmp/go \
    && chown -R ledger:ledger /data /tmp/go-cache /tmp/go
COPY . ./
RUN cd workspace \
    && go vet ./... \
    && go test ./... \
    && go build -trimpath -ldflags="-s -w" -o /usr/local/bin/order-ledger ./cmd/server \
    && chown -R ledger:ledger /app
USER ledger
ENV HOME=/tmp \
    GOCACHE=/tmp/go-cache \
    GOPATH=/tmp/go \
    PORT=8080 \
    ORDER_LEDGER_DATA_FILE=/data/order-ledger.state
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/order-ledger"]
