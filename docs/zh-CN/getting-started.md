[English](../getting-started.md) | **简体中文**

# 快速入门

本指南介绍如何通过 Docker Compose（PostgreSQL 或 SQLite）部署 **Onzoku**、从源码构建原生二进制文件、完成首次启动管理员配置、使用内置的 Kikite Web 应用，以及在反向代理后运行 Onzoku。

---

## 方式一：Docker Compose — PostgreSQL（推荐）

多架构镜像（`linux/amd64` 与 `linux/arm64`）发布于 `ghcr.io/pulsar-dt/onzoku:latest`。运行时镜像默认包含：

- 支持 SQLite FTS5 并**内置 Kikite Web SPA** 的静态 Onzoku Go 二进制文件（`v0.0.93`，每当 Kikite Web 发布新版本时，CI 会通过 `kikite-web-updated` 调度自动同步并重新构建；Web 静态资源支持智能缓存控制与 `.br`/`.gz` 预压缩附属文件协商）
- 内置 Docker **`HEALTHCHECK`**（每 30 秒探测 `http://127.0.0.1:${ONZOKU_PORT:-4100}/healthz`，启动宽限期 `15s`）
- 官方 GitHub Releases 同时提供预编译静态二进制文件 `onzoku-linux-amd64` 与 `onzoku-linux-arm64`
- `ffmpeg` 与 `ffprobe`（音频转码、HLS 自适应流媒体、EBU R128 ReplayGain、`.m4b` 有声书章节、声学分析器）
- `mpv`（服务端点唱机 Jukebox 模式）
- `python3`、`chromaprint`（`fpcalc`）以及预构建的 **Beets + AcoustID 虚拟环境**（`/opt/tagger-venv`，通过 `ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python` 自动接入）

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
```

编辑 `docker-compose.yml`，设置强密码 `POSTGRES_PASSWORD`、与之匹配的 `ONZOKU_DB_DSN` 以及宿主机上的音乐目录路径：

```yaml
services:
  postgres:
    image: postgres:16-alpine
    restart: unless-stopped
    environment:
      POSTGRES_USER: onzoku
      POSTGRES_PASSWORD: change-me-in-production
      POSTGRES_DB: onzoku
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U onzoku -d onzoku"]
      interval: 5s
      timeout: 3s
      retries: 12

  onzoku:
    image: ghcr.io/pulsar-dt/onzoku:latest
    restart: unless-stopped
    depends_on:
      postgres:
        condition: service_healthy
    ports:
      - "4100:4100"
    environment:
      ONZOKU_DB_DSN: "postgres://onzoku:change-me-in-production@postgres:5432/onzoku?sslmode=disable"
      ONZOKU_LIBRARIES: /music
    volumes:
      - /path/to/your/music:/music
      - onzoku_data:/data

volumes:
  pgdata:
  onzoku_data:
```

启动服务栈：

```bash
docker compose up -d
```

---

## 方式二：Docker Compose — SQLite（单容器部署）

对于中小规模部署或单容器场景，Onzoku 支持**启用 WAL 模式、FTS5 全文检索与 256 MiB mmap 的 SQLite**：

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
```

```yaml
services:
  onzoku:
    image: ghcr.io/pulsar-dt/onzoku:latest
    restart: unless-stopped
    ports:
      - "4100:4100"
    environment:
      ONZOKU_DB: sqlite
      ONZOKU_LIBRARIES: /music
    volumes:
      - /path/to/your/music:/music
      - onzoku_data:/data

volumes:
  onzoku_data:
```

### 容器权限与挂载说明

- **非 root 用户：** 容器默认以 `onzoku`（`UID 1000`，`GID 1000`）身份运行。如果你将宿主机目录绑定挂载到 `/data`（而非使用命名卷），请确保目录归属一致：
  ```bash
  mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data
  ```
  或者直接在 `onzoku` 服务配置中添加 `user: "${UID}:${GID}"`。
- **读写挂载 vs 只读挂载 `/music`：** 如果需要使用上传、`.lrc` 歌词附属文件保存、直接标签编辑或 Beets 媒体库重新打标功能，请以读写模式挂载 `/music`。若仅需只读扫描媒体库，可追加 `:ro`。

---

## 方式三：从源码构建与运行

### 环境依赖

- **Go 1.26+**，开启 **CGO**（`CGO_ENABLED=1`）并安装 C 编译器（`gcc`）以支持 SQLite FTS5
- 在 `PATH` 中可用的 **FFmpeg 与 `ffprobe`**（用于转码、HLS 流媒体、ReplayGain、`.m4b` 章节与声学分析器）
- 可选：`mpv`（点唱机）、`python3` + `chromaprint`（`fpcalc`），用于 Picard 风格 AcoustID + MusicBrainz 标签器或声学分析器

### 构建无界面（Headless）二进制文件

```bash
git clone https://github.com/Pulsar-DT/onzoku.git
cd onzoku
make build
./dist/onzoku --data ./data
```

> **重要提示：** 构建时务必启用 `-tags sqlite_fts5`（`make build` 已自动包含）。

### 构建内置 Kikite Web 应用的版本

如果本地已有 [Kikite](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md) 仓库（默认路径 `KIKITE_DIR=../kikite`）：

```bash
make build-full
./dist/onzoku --data ./data
```

或手动嵌入预构建的 Kikite Web 产物：

```bash
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 embed_web" -o dist/onzoku ./cmd/main
```

你也可以在运行时通过 `ONZOKU_WEB_DIR=/path/to/kikite/build/web` 让任意无界面 Onzoku 二进制文件直接托管静态 Web 目录。

---

## 首次启动管理员设置与内置 Kikite Web 应用

Onzoku 移除了不安全的固定默认密码，采用**安全首次启动引导**机制：

1. **预设初始管理员凭据（推荐用于自动化 / Docker Compose）：** 在首次启动前设置 `ONZOKU_ADMIN_USER`（默认 `admin`）与 `ONZOKU_ADMIN_PASSWORD`。
2. **一次性随机密码（未设置 `ONZOKU_ADMIN_PASSWORD` 时）：** 当数据库为空且未提供 `ONZOKU_ADMIN_PASSWORD` 时，Onzoku 会自动生成一个加密安全的**一次性随机密码**并输出到启动日志中（可通过 `docker compose logs onzoku` 查看）。
3. 在浏览器中打开 **`http://localhost:4100/`** 访问内置的 **Kikite Web 应用**（其中集成了完整的 **Server Admin** 服务器管理面板 —— Onzoku 没有独立的 `/admin/` HTML 页面）。内置 Web 服务自动区分 `index.html`/服务工作线程（不缓存）与带哈希的静态资源（长效不可变缓存），并在客户端支持时优先返回预压缩的 `.br`（Brotli）或 `.gz`（Gzip）附属文件。
4. 使用上述管理员账号登录，登录后可在自助账号设置或 **Settings → Server admin → Users** 中修改密码或重命名用户名。
5. 前往 **Settings → Server admin → Libraries** 检查你的音乐文件夹并启动首次媒体库扫描。
6. 前往 **Settings → Server admin → Settings** 配置实时服务器设置（文件监听、定时扫描间隔、ReplayGain、上传、联邦与公网 URL）。

OpenSubsonic API 位于 `http://localhost:4100/rest/`，可供 Kikite（桌面、移动、TV、车载、Web）及第三方客户端（Symfonium、Feishin、Tempo、Amperfy 等）连接。对于 Android TV / Google TV / Fire TV 客户端，可通过 **TV 二维码设备配对**轻松登录（扫描电视屏幕上的二维码，或在 **Settings → Server & Account → Pair a TV / Device** 中输入 6 位配对码）。

---

## 反向代理配置

强烈建议在支持 TLS 终止的反向代理（Caddy、Nginx、Traefik 等）后运行 Onzoku —— 这对于**公开分享（Public Shares）**、**联邦一起听**、**TV 二维码配对链接**、**Discord「Join Listen-Along」按钮**以及**绝对地址的 `artistImageUrl` / `publicCover.view` URL** 尤为重要。

### Onzoku 如何解析公网基础 URL

Onzoku 按以下优先级解析外部访问 URL：

1. **显式配置的 `PublicURL`**（`ONZOKU_PUBLIC_URL`、`config.json` 中的 `publicUrl`，或 **Server Admin → Settings** 中的实时 `publicUrl`）。
2. **反向代理请求头**（`X-Forwarded-Proto` 与 `X-Forwarded-Host`）—— **仅当直连对端 IP 匹配 `ONZOKU_TRUSTED_PROXIES` 时才会被信任**（并校验防止 Host 注入）。来自非受信任对端的伪造 `X-Forwarded-*` 请求头会被忽略。
3. **请求自带的 `Host` 请求头**（协议根据是否使用 TLS 推断）。

配置 `ONZOKU_TRUSTED_PROXIES`（例如 `127.0.0.1,172.16.0.0/12`）后，只要传入的代理请求 URL 公网可达，Onzoku 还会自动缓存**观测到的公网基础 URL**，以便服务端 Discord Rich Presence 同步等后台任务自动生成有效的 `https://` 公开链接。为确保链接始终确定可控，仍建议显式设置 `ONZOKU_PUBLIC_URL`（或实时 `publicUrl`）。

> **反向代理 SSO / Forward Auth：** 如果你的反向代理通过 Authelia、Authentik 或 Pomerium 负责用户身份认证，可以启用 `ONZOKU_PROXY_AUTH_ENABLED=true` 开启受信任请求头认证（需同时配置 `ONZOKU_TRUSTED_PROXIES`；详见 [配置与环境变量](./configuration-and-environment.md)）。

### Caddy 示例

Caddy 会自动传递 `X-Forwarded-Proto` 与 `X-Forwarded-Host`，并原生支持无缓冲的 SSE 与音频流式传输：

```caddy
music.example.com {
    reverse_proxy 127.0.0.1:4100
}
```

### Nginx 示例

需为 Server-Sent Events（`/rest/onzoku/events`、`/rest/onzoku/sessions/events`、`/rest/onzoku/sessions/guest/events`）关闭代理缓冲，并放宽上传请求体大小限制：

```nginx
server {
    listen 443 ssl http2;
    server_name music.example.com;

    # 需大于或等于 ONZOKU_UPLOAD_MAX_MB（默认 500M）
    client_max_body_size 512m;

    location / {
        proxy_pass http://127.0.0.1:4100;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;

        # 一起听 SSE 事件流与分块转码流必需配置
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }
}
```

---

## 下一步

- [配置与环境变量](./configuration-and-environment.md) —— 调优数据库、缓存、转码与全部环境变量。
- [媒体库、权限与用户](./libraries-permissions-and-users.md) —— 添加媒体库、邀请用户与管理权限边界。
- [一起听与联邦](./listen-along-and-federation.md) —— 开启同服共享与跨服务器联邦听歌会话。
