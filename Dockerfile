# syntax=docker/dockerfile:1

# 基础镜像可覆盖（例如 gcr.io 不可达时换成镜像站）。
ARG NODE_IMAGE=node:22-alpine
ARG GO_IMAGE=golang:1.22-alpine
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot

FROM ${NODE_IMAGE} AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
# 对外子路径，构建期确定：前端 base 与服务端路由前缀都取自它；"/" 表示挂在根路径。
# 例：docker build --build-arg BASE_PATH=/clip .   反代时必须保留该前缀（不剥前缀）。
ARG BASE_PATH=/clip
ENV BASE_PATH=${BASE_PATH}
# vite 把产物输出到 ../internal/webui/dist（被 go:embed 内嵌）
RUN mkdir -p /src/internal/webui/dist && npm run build

FROM ${GO_IMAGE} AS build
WORKDIR /src
# 国内网络默认 goproxy.cn；可用 --build-arg GOPROXY=https://proxy.golang.org,direct 覆盖。
ARG GOPROXY=https://goproxy.cn,direct
ENV CGO_ENABLED=0 GOFLAGS=-trimpath GOPROXY=${GOPROXY}
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
ARG VERSION=dev
ARG BASE_PATH=/clip
RUN set -eu; \
    prefix="$(printf '%s' "${BASE_PATH}" | sed -e 's#^/*##' -e 's#/*$##')"; \
    case "${prefix}" in *[!A-Za-z0-9._~/-]*) echo "BASE_PATH 只允许字母数字及 . _ ~ - /：${BASE_PATH}" >&2; exit 1;; esac; \
    [ -z "${prefix}" ] || prefix="/${prefix}"; \
    go build -ldflags "-s -w -X main.version=${VERSION} -X github.com/kh-chen/shared-clipboard/internal/server.Prefix=${prefix}" \
      -o /out/shared-clipboard ./cmd/shared-clipboard; \
    mkdir -p /out/data && chown 65532:65532 /out/data

# distroless/static 已含 CA 证书、tzdata（可用 TZ 环境变量）与 nonroot(65532) 用户；应用本身不发起外网请求。
FROM ${RUNTIME_IMAGE}
COPY --from=build /out/shared-clipboard /usr/local/bin/shared-clipboard
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=60s --timeout=5s --start-period=15s --retries=3 \
  CMD ["/usr/local/bin/shared-clipboard", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/shared-clipboard"]
CMD ["serve", "-config", "/etc/shared-clipboard/config.yaml"]
