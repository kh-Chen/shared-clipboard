# Shared Clipboard（共享剪贴板）

自建的跨设备共享剪贴板：在任一设备的浏览器里**主动发布**文本、图片或小文件，使用同一白名单 key 的其他设备打开网页即可查看、复制、下载。

- 后端：Go 单静态二进制（纯 Go SQLite `modernc.org/sqlite`，无需 CGO），前端内嵌（Vite + Preact + TypeScript + Tailwind）。
- 部署形态：挂在现有域名的子路径（默认 `/clip/`，**构建时可配置**，见下文「自定义子路径」），由 Nginx 反代到本服务（**不剥前缀**）。
- 限额：文本 ≤ 10 KB；图片/任意文件 ≤ 5 MB；每空间最多 100 条或 200 MB，超出自动淘汰最旧条目（并同步删除磁盘文件）。超过 2000 万像素的图片仍会保存，但当作普通文件，不生成缩略图。
- 鉴权：服务端 key 白名单 + 来源 IP 失败限流；浏览器端 key 只存在页面内存，刷新即清除。

## 一分钟本地跑通

需要 Go 1.22+ 和 Node 18+（仅构建时需要 Node）。

```bash
make run          # 构建前端 + 后端并以 config.example.yaml 启动
# 打开 http://127.0.0.1:8080/clip/ ，口令输入 demo-key
```

`config.example.yaml` 里的 `demo-key` 仅用于本地试跑，**部署前务必替换**。

## 构建

```bash
make build        # 先构建 web 到 internal/webui/dist，再编译 ./shared-clipboard
make test         # go vet + go test + 前端单测
```

等价的手动步骤：

```bash
cd web && npm ci && npm run build && cd ..          # 产物输出到 internal/webui/dist（被 go:embed 内嵌）
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o shared-clipboard ./cmd/shared-clipboard
```

前端开发：先 `./shared-clipboard serve -config config.example.yaml`，再 `cd web && npm run dev`，访问 `http://localhost:5173/clip/`（`/clip/api` 已代理到 8080）。

### 自定义子路径（BASE_PATH）

子路径在**构建阶段**确定（默认 `/clip`）：前端 `base`（页面资源、manifest、API 前缀）与服务端路由前缀（Go 变量 `server.Prefix`，经 `-ldflags -X` 注入）必须一致，所以不能运行时修改，改了要重新构建。

```bash
make build BASE_PATH=/clip2                       # 本地构建
docker build --build-arg BASE_PATH=/clip2 -t shared-clipboard .   # 镜像构建
```

`BASE_PATH` 可写 `/clip`、`clip`、`/a/b/`（自动规整），`/` 表示挂在根路径；只允许字母、数字及 `. _ ~ - /`。Nginx 的 `location` 与 `proxy_pass` 都要对应，且不剥前缀。

## 配置与白名单

复制 `config.example.yaml` 到 `/etc/shared-clipboard/config.yaml`（权限 `0600`）：

```yaml
listen: 127.0.0.1:8080
data_dir: /var/lib/shared-clipboard
keys:
  - sha256:<64 位十六进制>
```

- **白名单为空时服务拒绝启动**；不在白名单内的 key 一律返回 401，且不会创建空间或文件。
- key 不限制长度与字符集（中文、emoji、空格都可以）。条目可以写成：
  - `sha256:<hex>`（推荐）：用内置命令生成，配置文件里不出现明文。
    ```bash
    printf '%s' '你的key' | ./shared-clipboard hash-key
    # 或：./shared-clipboard hash-key '你的key'（会进入 shell 历史，不推荐）
    ```
  - 明文：启动时立即哈希；会输出一条告警。
- 增删 key 后需要重启服务（第一版不支持热加载）。
- 每个 key 对应一个互相隔离的空间，空间标识是 `sha256(key)` 的前 32 位十六进制，数据库与磁盘上都不出现明文 key。

其余可调项（限额、限流、全局容量兜底）见 `config.example.yaml` 注释。

### 限流默认值

| 项 | 默认 |
|---|---|
| 同一 IP 60 秒内鉴权失败 5 次 | 冷却 300 秒，期间一律 `429` |
| 每 IP 业务请求 | 240 次/分钟（缩略图、轮询都会计入；比 60 次/分钟宽松，避免一屏缩略图被误限） |
| 每 IP 发布/上传 | 20 次/分钟 |

只有当请求直接来自本机回环地址（即 Nginx）时才信任 `X-Real-IP`，外部无法通过伪造该头绕过限流。

## 部署（systemd + Nginx）

```bash
sudo useradd --system --home /var/lib/shared-clipboard --shell /usr/sbin/nologin clipboard
sudo install -m 0755 shared-clipboard /usr/local/bin/shared-clipboard
sudo install -d -m 0750 /etc/shared-clipboard
sudo install -m 0640 -g clipboard config.example.yaml /etc/shared-clipboard/config.yaml   # 然后编辑：改 data_dir 与 keys
sudo install -m 0644 deploy/shared-clipboard.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now shared-clipboard
curl http://127.0.0.1:8080/clip/api/healthz        # {"status":"ok"}
```

> 配置里的 `data_dir` 请改为 `/var/lib/shared-clipboard`。服务单元启用了 `ProtectSystem=strict`，仅该目录可写。

### Nginx

把 `deploy/nginx-clip.conf` 里的两个 `location` 放进现有 HTTPS `server { }` 块（域名、证书、HSTS 沿用现有配置）：

```nginx
location = /clip {
    return 301 /clip/;
}

location /clip/ {
    client_max_body_size 6m;
    proxy_pass http://127.0.0.1:8080;      # 不写 URI、不加结尾斜杠，保留 /clip 前缀
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Connection "";
}
```

要点：

- 一定要用精确匹配 `location = /clip` 做跳转，避免误伤 `/clipboard` 之类的路径。
- `proxy_pass http://127.0.0.1:8080;` 末尾**不能**带 `/`，否则前缀被剥掉，回环上会变成 `/api/...`。
- 默认 `combined` 日志格式不含自定义请求头；若自定义了 `log_format`，不要记录 `$http_x_clipboard_key`。
- 改挂载路径：构建时设置 `BASE_PATH`（见「自定义子路径」），并让 Nginx `location` 与之一致；不需要再改源码。
- HTTP 请求请在站点层面 301 到 HTTPS（本服务不直接对公网提供 TLS）。

## Docker 部署

镜像为多阶段构建（Node 构建前端 → Go 静态二进制 → `gcr.io/distroless/static-debian12:nonroot`），无 shell、含 CA 证书与时区库，压缩后约 5 MB（本地显示约 21 MB 磁盘占用）。容器内监听 `0.0.0.0:8080`，数据目录 `/data`，配置 `/etc/shared-clipboard/config.yaml`。

### 最短步骤（docker compose）

```bash
git clone https://github.com/kh-Chen/shared-clipboard && cd shared-clipboard
cp deploy/docker/config.docker.example.yaml config.yaml && chmod 600 config.yaml   # 编辑：把 keys 换成自己的 sha256 摘要
mkdir -p data                                                                       # 先建好，避免被 Docker 以 root 创建
docker compose up -d --build
curl http://127.0.0.1:8080/clip/api/healthz                                         # {"status":"ok"}
```

构建参数（`docker build --build-arg` 或 `docker-compose.yml` 的 `build.args`，compose 里可用同名环境变量/`.env` 覆盖）：

| ARG | 默认 | 说明 |
|---|---|---|
| `BASE_PATH` | `/clip` | 对外子路径，同时决定前端 base 与服务端前缀；`/` 为根路径 |
| `GOPROXY` | `https://goproxy.cn,direct` | `go mod download` 代理，直连 `proxy.golang.org` 不通时有用；可改回 `https://proxy.golang.org,direct` |
| `VERSION` | `dev` | 写入二进制的版本号 |
| `NODE_IMAGE` / `GO_IMAGE` / `RUNTIME_IMAGE` | `node:22-alpine` / `golang:1.22-alpine` / `gcr.io/distroless/static-debian12:nonroot` | 基础镜像，`gcr.io` 等不可达时可换镜像站 |

生成 key 摘要（不用装 Go）：`docker run --rm shared-clipboard hash-key '你的key'`，把输出的 `sha256:...` 填进 `config.yaml` 的 `keys`。改完配置后 `docker compose restart`。

常用命令：`docker compose logs -f`、`docker compose pull/build` 后 `docker compose up -d` 升级、`docker compose down` 停止（数据保留在 `./data`）。

### 配置如何进容器

- 配置文件：`docker-compose.yml` 把宿主机 `./config.yaml` 只读挂载到 `/etc/shared-clipboard/config.yaml`。示例见 `deploy/docker/config.docker.example.yaml`（白名单 `keys`、`limits`、`rate_limit` 与根目录 `config.example.yaml` 一致）。`config.yaml` 已在 `.gitignore`，不会被提交。
- 本项目没有环境变量形式的配置项，白名单只能写在配置文件里。可选的环境变量只有 compose 层面的：`TZ`（日志时区，默认 `Asia/Shanghai`）、`PUID`/`PGID`（容器运行用户，默认 `1000:1000`，需要能写 `./data`；用 `id -u` / `id -g` 查看，可写进同目录 `.env`）、`VERSION`（构建时写入版本号）。
- 不用 compose 时：

```bash
docker build -t shared-clipboard .
docker run -d --name shared-clipboard --restart unless-stopped \
  --user "$(id -u):$(id -g)" -p 127.0.0.1:8080:8080 \
  -v "$PWD/data:/data" -v "$PWD/config.yaml:/etc/shared-clipboard/config.yaml:ro" \
  shared-clipboard
```

### 家庭服务器约定（ckh-server）

该机器的约定目录与端口，示例文件见 `deploy/docker/shared-clipboard.yml`：

| 项 | 约定 |
|---|---|
| 构建上下文 | `/docker/build/shared-clipboard`（把本仓库 clone 到这里） |
| compose 文件 | `/docker/compose/yml/shared-clipboard.yml`（即 `deploy/docker/shared-clipboard.yml` 的拷贝） |
| 状态/配置 | `/docker/appdata/shared-clipboard/data`、`/docker/appdata/shared-clipboard/config.yaml` |
| 端口 | 宿主 `60010` → 容器 `8080`（容器内端口任意，由 `config.yaml` 的 `listen` 决定；镜像默认按 8080 做健康检查） |
| 子路径 | 构建参数 `BASE_PATH`（默认 `/clip`），Nginx 反代到 `127.0.0.1:60010` 并保留前缀 |
| 运行用户 | `1000:1000`（`chenkh`），`chenkh` 有 sudo，用于建 `/docker` 下目录与重载 Nginx |

```bash
sudo install -d -o chenkh -g chenkh /docker/build/shared-clipboard /docker/appdata/shared-clipboard/data
git clone https://github.com/kh-Chen/shared-clipboard /docker/build/shared-clipboard
cp /docker/build/shared-clipboard/deploy/docker/config.docker.example.yaml /docker/appdata/shared-clipboard/config.yaml   # 换成自己的 sha256 key
cp /docker/build/shared-clipboard/deploy/docker/shared-clipboard.yml /docker/compose/yml/shared-clipboard.yml
docker compose -f /docker/compose/yml/shared-clipboard.yml up -d --build        # 非默认路径：BASE_PATH=/xxx docker compose ... --build
curl http://127.0.0.1:60010/clip/api/healthz
```

### 数据持久化

`./data` 挂载到容器 `/data`，内容与「数据目录与备份」一节相同（`meta.db`、`blobs/`），备份方式也相同，直接在宿主机备份 `./data` 即可。容器重建/升级不影响数据；数据同样是明文，注意目录权限。

### 与主机 Nginx 配合

compose 默认只把端口发布到宿主机回环（`127.0.0.1:8080:8080`），不占 80/443，也不对局域网/公网直接暴露。`deploy/nginx-clip.conf` 的 `proxy_pass http://127.0.0.1:8080;` 就是指向容器；如需换宿主机端口（如家庭服务器的 `60010`），改 compose 里 `ports` 左边的数字，并同步改 Nginx 的 `proxy_pass` 端口。`location` 前缀必须等于构建时的 `BASE_PATH`。

### 注意点

- **真实来源 IP**：应用只信任回环地址传来的 `X-Real-IP`。容器里看到的 Nginx 连接来自 Docker 网桥网关（不是回环），所以示例配置里加了 `trusted_proxies: [172.31.250.0/24]`，并在 compose 里固定了同一网段；否则所有访客会共用一个限流桶（一个人输错 key 就会把大家冷却）。网段与现有网络冲突时，`docker-compose.yml` 的 `subnet` 与 `config.yaml` 的 `trusted_proxies` 两处一起改。
- **`./data` 权限**：容器以 `PUID:PGID` 运行，目录属主必须与之相符，否则启动时报无法创建数据库；用 root 创建过的话执行 `sudo chown -R $(id -u):$(id -g) data`。
- 容器根文件系统只读、丢弃全部 capability，只有 `/data` 可写。
- 容器自带健康检查（`shared-clipboard healthcheck` 探测 `<BASE_PATH>/api/healthz`，会确认数据库还能响应），`docker compose ps` 可见 `healthy`。间隔 60 秒，避免在小内存机器上频繁拉起整个二进制。
- **内存**：compose 把容器限制在 512MB，且 `memswap_limit` 与之一致，容器不会再额外占用宿主机 swap。进程内 `GOMEMLIMIT=384MiB`，把余量留给健康检查进程和非堆内存。超过上限时容器会被杀掉并按 `restart` 拉起，而不是把整机打进 swap。日志驱动限制为 10MB×3 个文件。systemd 单元同样设了 `MemoryMax=512M`。
- 示例配置里的 `demo-key` 仅供试跑，上线前务必替换。

## API 概览

所有业务接口都在 `/clip/api/v1` 下，必须带请求头 `X-Clipboard-Key: <base64url(utf8(key))>`（无填充）。key **不要**放进 URL。

| 方法与路径 | 说明 |
|---|---|
| `GET /clip/api/healthz` | 健康检查，无需鉴权；数据库不可用时返回 503 |
| `GET /clip/api/v1/space` | 校验 key，返回限额与 `item_count` / `used_bytes` / `revision` |
| `GET /clip/api/v1/items?limit&before_id&since_id&q` | 列表、翻页、增量轮询、搜索 |
| `POST /clip/api/v1/items/text` | `{"text": "..."}`，UTF-8 ≤ 10240 字节 |
| `POST /clip/api/v1/items/file` | `multipart/form-data` 字段 `file`，≤ 5 MiB；自动识别 `image` / `file` |
| `GET /clip/api/v1/items/{id}/thumb` | 图片缩略图（最长边 320px JPEG） |
| `GET /clip/api/v1/items/{id}/blob[?download=1]` | 原文件；非图片或 `download=1` 强制 `attachment` |
| `DELETE /clip/api/v1/items/{id}` | 删除单条 |
| `DELETE /clip/api/v1/items?confirm=true` | 清空当前空间 |

错误统一为 `{"error":{"code","message"}}`，常见 code：`INVALID_KEY`(401)、`RATE_LIMITED`(429)、`TEXT_TOO_LARGE`/`FILE_TOO_LARGE`(413)、`VALIDATION_ERROR`(400)、`NOT_FOUND`(404)、`STORAGE_FULL`(507)、`BUSY`(503，同时处理的请求已满)、`UNAVAILABLE`(503，数据库不可用)。

## 安全与隐私说明

- **服务端明文存储**：第一版不做静态加密，`meta.db` 与 `blobs/` 中的文本和文件均为明文，能读取该目录的人（root 或服务账户）可直接看到内容。请勿长期留存银行卡密码、私钥等高敏信息，用完及时删除或清空。
- 传输加密依赖 Nginx 的 HTTPS；key 通过请求头传输，不进入 URL。
- 应用日志只记录方法、路径、状态码、字节数、耗时、`space` 前 8 位和来源 IP，不含 key、查询串、文本正文。
- 用户内容一律按不可信数据处理：文本以纯文本渲染；下载强制 `attachment` + `nosniff` + `Content-Security-Policy: default-src 'none'; sandbox`；`.html`/`.svg` 等一律按普通文件处理；图片解码前先检查像素上限（默认 2000 万像素，配置最高 2400 万，单边 ≤ 16384），超限或损坏的图片降级为普通文件。JSON 嵌套超过 8 层、搜索词超过 200 个字符会直接拒绝。
- 页面带 CSP（`script-src 'self'`、`frame-ancestors 'none'` 等），不引入任何第三方脚本或统计。
- 浏览器端 key 只保存在 JS 内存；不写 `localStorage` / `sessionStorage` / `IndexedDB` / Cookie / Cache API / URL。

## 数据目录与备份

```text
data_dir/
├── meta.db(-wal/-shm)     # SQLite（WAL）
├── tmp/                   # 上传临时文件，启动时清空
└── blobs/<space_id>/{orig,thumb}/<item_id>
```

启动时会清理 `tmp/` 并删除 `blobs/` 中不被数据库引用的孤儿文件。备份：

```bash
sqlite3 /var/lib/shared-clipboard/meta.db ".backup '/backup/meta.db'"
rsync -a /var/lib/shared-clipboard/blobs/ /backup/blobs/
```

## 同步机制

打开并验证 key 后立即拉取；顶部「刷新」手动拉取；页面可见时每 15 秒用 `since_id` 增量轮询（`revision` 未变则无 UI 变化，检测到其他端删除/淘汰时自动整页刷新）；页面隐藏时停止轮询，切回可见（距上次同步 > 5 秒）立即同步一次。

## 目录结构

```text
cmd/shared-clipboard/   入口：serve / hash-key / version
internal/config|auth|store|media|device|server|webui
web/                    Vite + Preact + TS + Tailwind（base 由 BASE_PATH 决定，默认 /clip/）
deploy/                 systemd 单元、Nginx 片段、Docker 配置示例（deploy/docker）
Dockerfile, docker-compose.yml   容器化部署（BASE_PATH / GOPROXY 构建参数）
```

## 已知限制（第一版）

- 白名单需重启生效，无热加载、无在线管理。
- 无 WebSocket/SSE，同步延迟最长约 15 秒；无断点续传/分片。
- 缩略图仍会把**一张**图片完整解码进内存（默认最多 2000 万像素；24MP 的 PNG 大约 96MB）。全进程同时只解码一张。JPEG 不再整文件读入内存，GIF 只解第一帧。再往上是容器 512MB 上限。
- 搜索使用 SQLite `LIKE`（ASCII 不区分大小写，中文按字面匹配）。
- 只做了 Chromium 的自动化浏览器验证；Firefox / Safari / iOS / Android 真机未实测。
