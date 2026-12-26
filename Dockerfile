FROM golang:1.27-alpine3.24 AS sqlcipher
# Build SQLCipher from a pinned release instead of Alpine's older package so
# plaintext and encrypted deployments run the same SQLite as go-sqlite3.
ARG SQLCIPHER_VERSION=4.21.0
# GitHub generates archive tarballs on demand. If the checksum ever stops
# matching, re-verify the release before updating it.
ARG SQLCIPHER_SHA256=d5dbdde14020dcfaf30467b76481d3ea69abfd587197ada3faa56da85749895e
RUN apk add --no-cache gcc make musl-dev openssl-dev openssl-libs-static
WORKDIR /tmp/sqlcipher
RUN wget -qO sqlcipher.tar.gz "https://github.com/sqlcipher/sqlcipher/archive/refs/tags/v${SQLCIPHER_VERSION}.tar.gz" \
    && echo "${SQLCIPHER_SHA256}  sqlcipher.tar.gz" | sha256sum -c - \
    && tar xzf sqlcipher.tar.gz --strip-components=1 \
    && ./configure --prefix=/opt/sqlcipher --disable-shared --disable-tcl --disable-readline \
        --enable-fts5 --with-tempstore=yes \
        CFLAGS="-O2 -DSQLITE_HAS_CODEC -DSQLITE_EXTRA_INIT=sqlcipher_extra_init -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown -DSQLITE_ENABLE_RTREE -DSQLITE_ENABLE_FTS3 -DSQLITE_ENABLE_FTS3_PARENTHESIS -DSQLITE_DEFAULT_WAL_SYNCHRONOUS=1" \
        LDFLAGS="-lcrypto" \
    && make -j"$(nproc)" install-lib install-headers

FROM golang:1.27-alpine3.24 AS build
RUN apk add --no-cache gcc musl-dev openssl-dev openssl-libs-static
COPY --from=sqlcipher /opt/sqlcipher /opt/sqlcipher
# go-sqlite3's libsqlite3 tag links -lsqlite3, which resolves to the static
# SQLCipher library. SQLCipher uses OpenSSL's libcrypto for AES and HMAC.
ENV CGO_ENABLED=1 CGO_CFLAGS=-I/opt/sqlcipher/include CGO_LDFLAGS="-L/opt/sqlcipher/lib -lsqlite3 -lcrypto"
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./

FROM build AS test
RUN go vet -tags "goolm sqlite_fts5 libsqlite3 sqlcipher" . \
    && go test -tags "goolm sqlite_fts5 libsqlite3 sqlcipher" .

FROM build AS binary
RUN go build -tags "goolm sqlite_fts5 libsqlite3" -trimpath \
    -ldflags "-s -w -linkmode external -extldflags -static" -o /out/matrix-mcp .

FROM alpine:3.24
# The MCP Registry checks that this matches the name in server.json.
LABEL io.modelcontextprotocol.server.name="io.github.Antoni-Czaplicki/matrix-mcp"
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 mcp && mkdir /data && chown mcp:mcp /data
COPY --from=binary /out/matrix-mcp /usr/local/bin/matrix-mcp
USER mcp
ENV DATA_DIR=/data LISTEN_ADDR=:8080
VOLUME /data
EXPOSE 8080
# /healthz also fails while the homeserver is down, and a restart would not help then.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD wget -qO- http://127.0.0.1:8080/livez || exit 1
ENTRYPOINT ["/usr/local/bin/matrix-mcp"]
