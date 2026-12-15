FROM golang:1.26-alpine AS build

# MinIO Community 的原镜像已无法拉取，从固定的官方发行标签构建服务端。
ARG GOPROXY=https://proxy.golang.org
ENV GOPROXY=${GOPROXY} CGO_ENABLED=0
WORKDIR /src
# 此 Go 模块版本对应 RELEASE.2025-10-15T17-29-55Z。
RUN GOBIN=/out go install -trimpath -ldflags="-s -w" github.com/minio/minio@v0.0.0-20251015172955-9e49d5e7a648

FROM alpine:3.23
COPY --from=build /out/minio /usr/local/bin/minio
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENTRYPOINT ["/usr/local/bin/minio"]
