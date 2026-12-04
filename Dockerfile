FROM golang:1.27-alpine3.24 AS build
RUN apk add --no-cache gcc musl-dev sqlcipher-dev \
    && mkdir -p /opt/sqlcipher/lib \
    && ln -s /usr/lib/libsqlcipher.so /opt/sqlcipher/lib/libsqlite3.so
# go-sqlite3's libsqlite3 tag normally links -lsqlite3. Resolve it to
# SQLCipher and use the matching C headers.
ENV CGO_ENABLED=1 CGO_CFLAGS=-I/usr/include/sqlcipher CGO_LDFLAGS=-L/opt/sqlcipher/lib
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./

FROM build AS test
RUN go test -tags "goolm sqlite_fts5 libsqlite3 sqlcipher" .

FROM build AS binary
RUN go build -tags "goolm sqlite_fts5 libsqlite3" -trimpath \
    -ldflags "-s -w" -o /out/matrix-mcp .

FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata sqlcipher-libs && adduser -D -u 10001 mcp && mkdir /data && chown mcp:mcp /data
COPY --from=binary /out/matrix-mcp /usr/local/bin/matrix-mcp
USER mcp
ENV DATA_DIR=/data LISTEN_ADDR=:8080
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/matrix-mcp"]
