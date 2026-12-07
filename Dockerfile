# Reproducible build: dependencies are resolved from the committed go.mod /
# go.sum (no `go mod tidy`, which would rewrite them), materialized with
# `go mod vendor`, and compiled with -mod=vendor so the compiler itself never
# reaches the network. Works with both the BuildKit and the legacy builder.
FROM golang:1.27.0 AS builder
WORKDIR /go/src/github.com/flytiger-eco/device-plugin-for-sail
COPY . .

# Neutral module-proxy default; override for restricted networks with
# `docker build --build-arg GOPROXY=<your-proxy>`.
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY} \
    CGO_ENABLED=1
RUN go mod vendor && \
    go build -mod=vendor -ldflags "-s -w" -trimpath -o /usr/bin/device-plugin-for-sail cmd/main.go

FROM ubuntu:24.04
COPY --from=builder /usr/bin/device-plugin-for-sail /usr/bin/device-plugin-for-sail
COPY run.sh /opt/run.sh

RUN apt-get update && \
    apt-get install -y curl && \
    apt-get upgrade -y && \
    rm -rf /var/cache/apt/

# Runtime libraries: libhgml.so / libuki.so (T-Head SAIL SDK/driver, x86-64)
# are proprietary components and are NOT bundled in this image. Provide them
# at runtime via a host mount from the node's SDK installation (with
# LD_LIBRARY_PATH pointing at the mount) or an authorized base image.
# See the "Runtime libraries" section of README.md.

RUN chmod +x /usr/bin/device-plugin-for-sail && \
    chmod +x /opt/run.sh
CMD ["/opt/run.sh"]
