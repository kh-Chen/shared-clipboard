# Shared Clipboard（共享剪贴板）

自建的跨设备共享剪贴板：在任一设备的浏览器里**主动发布**文本、图片或小文件，使用同一白名单 key 的其他设备打开网页即可查看、复制、下载。

- 后端：Go 单静态二进制（纯 Go SQLite `modernc.org/sqlite`，无需 CGO），前端内嵌（Vite + Preact + TypeScript + Tailwind）。
- 部署形态：挂在现有域名的子路径 `/clip/`，由 Nginx 反代到 `127.0.0.1:8080`（**不剥前缀**）。
- 限额：文本 ≤ 10 KB；图片/任意文件 ≤ 5 MB；每空间最多 100 条或 200 MB，超出自动淘汰最旧条目（并同步删除磁盘文件）。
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
- 改挂载路径需要同时改 `web/vite.config.ts` 的 `base`、Go 里的 `server.Prefix`、Nginx `location`。
- HTTP 请求请在站点层面 301 到 HTTPS（本服务不直接对公网提供 TLS）。

## API 概览

所有业务接口都在 `/clip/api/v1` 下，必须带请求头 `X-Clipboard-Key: <base64url(utf8(key))>`（无填充）。key **不要**放进 URL。

| 方法与路径 | 说明 |
|---|---|
| `GET /clip/api/healthz` | 健康检查，无需鉴权 |
| `GET /clip/api/v1/space` | 校验 key，返回限额与 `item_count` / `used_bytes` / `revision` |
| `GET /clip/api/v1/items?limit&before_id&since_id&q` | 列表、翻页、增量轮询、搜索 |
| `POST /clip/api/v1/items/text` | `{"text": "..."}`，UTF-8 ≤ 10240 字节 |
| `POST /clip/api/v1/items/file` | `multipart/form-data` 字段 `file`，≤ 5 MiB；自动识别 `image` / `file` |
| `GET /clip/api/v1/items/{id}/thumb` | 图片缩略图（最长边 320px JPEG） |
| `GET /clip/api/v1/items/{id}/blob[?download=1]` | 原文件；非图片或 `download=1` 强制 `attachment` |
| `DELETE /clip/api/v1/items/{id}` | 删除单条 |
| `DELETE /clip/api/v1/items?confirm=true` | 清空当前空间 |

错误统一为 `{"error":{"code","message"}}`，常见 code：`INVALID_KEY`(401)、`RATE_LIMITED`(429)、`TEXT_TOO_LARGE`/`FILE_TOO_LARGE`(413)、`VALIDATION_ERROR`(400)、`NOT_FOUND`(404)、`STORAGE_FULL`(507)。

## 安全与隐私说明

- **服务端明文存储**：第一版不做静态加密，`meta.db` 与 `blobs/` 中的文本和文件均为明文，能读取该目录的人（root 或服务账户）可直接看到内容。请勿长期留存银行卡密码、私钥等高敏信息，用完及时删除或清空。
- 传输加密依赖 Nginx 的 HTTPS；key 通过请求头传输，不进入 URL。
- 应用日志只记录方法、路径、状态码、字节数、耗时、`space` 前 8 位和来源 IP，不含 key、查询串、文本正文。
- 用户内容一律按不可信数据处理：文本以纯文本渲染；下载强制 `attachment` + `nosniff` + `Content-Security-Policy: default-src 'none'; sandbox`；`.html`/`.svg` 等一律按普通文件处理；图片解码前先检查像素上限（默认 5000 万像素，单边 ≤ 16384），超限或损坏的图片降级为普通文件。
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
web/                    Vite + Preact + TS + Tailwind（base: /clip/）
deploy/                 systemd 单元、Nginx 片段
```

## 已知限制（第一版）

- 白名单需重启生效，无热加载、无在线管理。
- 无 WebSocket/SSE，同步延迟最长约 15 秒；无断点续传/分片。
- 缩略图生成会把图片解码进内存（5000 万像素约 200 MB 瞬时内存），小内存机器可调低 `limits.max_image_pixels`。
- 搜索使用 SQLite `LIKE`（ASCII 不区分大小写，中文按字面匹配）。
- 只做了 Chromium 的自动化浏览器验证；Firefox / Safari / iOS / Android 真机未实测。
