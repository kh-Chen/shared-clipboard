# syntax=docker/dockerfile:1

FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
# vite 把产物输出到 ../internal/webui/dist（被 go:embed 内嵌）
RUN mkdir -p /src/internal/webui/dist && npm run build

FROM golang:1.22-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
ARG VERSION=dev
RUN go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/shared-clipboard ./cmd/shared-clipboard \
 && mkdir -p /out/data && chown 65532:65532 /out/data

# distroless/static 已含 CA 证书、tzdata（可用 TZ 环境变量）与 nonroot(65532) 用户；应用本身不发起外网请求。
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/shared-clipboard /usr/local/bin/shared-clipboard
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/usr/local/bin/shared-clipboard", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/shared-clipboard"]
CMD ["serve", "-config", "/etc/shared-clipboard/config.yaml"]
