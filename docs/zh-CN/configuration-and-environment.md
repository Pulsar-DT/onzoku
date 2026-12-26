[English](../configuration-and-environment.md) | **简体中文**

# 配置与环境变量

Onzoku 按严格优先级解析启动配置：

```text
CLI 参数  >  ONZOKU_* 环境变量  >  JSON 配置文件  >  默认值
```

在 **Kikite → Settings → Server admin → Settings**（通过 `/rest/onzoku/settings`）修改的实时运行时设置会持久化到 `<data>/server_settings.json`，并在启动时和运行时即时生效，无需重启服务器。

---

## CLI 命令行参数与子命令

### 启动服务器（`onzoku [flags]`）

`onzoku` 二进制文件支持以下 5 个 CLI 参数：

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--config <path>` | `$ONZOKU_CONFIG`，若未设置且存在 `config.json` 则加载之 | JSON 配置文件路径。 |
| `--host <addr>` | `$ONZOKU_HOST`，否则为 `0.0.0.0` | HTTP 监听地址。 |
| `--port <n>` | `$ONZOKU_PORT`，否则为 `4100` | HTTP 监听端口（`1`–`65535`）。 |
| `--data <dir>` | `$ONZOKU_DATA`，否则为 `./data` | 持久化数据目录，用于存放数据库、缓存、密钥与日志。 |
| `--log-level <lvl>` | `$ONZOKU_LOG_LEVEL`，否则为 `info` | 日志级别：`debug`、`info`、`warn` 或 `error`。 |

### 备份归档恢复（`onzoku restore`）

使用 `onzoku restore` 子命令可离线校验并恢复由 `/rest/onzoku/admin/backup/bundle` 导出的 `.tar.gz` 备份归档包（含清单校验和、SQLite 完整性检查与主密钥指纹校验）：

```bash
# 仅校验归档包完整性、SHA-256 校验和与主密钥兼容性（不修改任何文件）
onzoku restore onzoku-backup.tar.gz --data-dir ./data --verify-only

# 停止服务器后执行原子恢复
onzoku restore onzoku-backup.tar.gz --data-dir ./data
```

| 参数 | 说明 |
|---|---|
| `--config <path>` | JSON 配置文件路径（默认 `$ONZOKU_CONFIG` 或 `config.json`）。 |
| `--data-dir <dir>`（别名 `--data`） | 目标数据目录（默认 `$ONZOKU_DATA` 或 `./data`）。 |
| `--master-key <key>` | 用于指纹校验的 AES 主密钥（默认依次读取 `$ONZOKU_MASTER_KEY`、配置文件或 `<data-dir>/master.key`）。 |
| `--verify-only` | 仅校验归档校验和、SQLite 完整性与主密钥兼容性，不写入或覆盖任何文件。 |
| `--allow-key-mismatch` | 即使主密钥指纹不匹配也继续恢复（注意：已加密的密码和第三方 Token 将无法解密）。 |

---

## 环境变量（`ONZOKU_*`）

布尔类型的环境变量接受 `true`/`false`、`on`/`off`、`1`/`0` 或 `yes`/`no`（不区分大小写）。

### 核心与存储

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_CONFIG` | `config.json` | JSON 配置文件路径。 |
| `ONZOKU_HOST` | `0.0.0.0` | HTTP 绑定地址。 |
| `ONZOKU_PORT` | `4100` | HTTP 监听端口。 |
| `ONZOKU_TRUSTED_PROXIES` | — | 以逗号分隔的受信任代理 IP 或 CIDR（如 `127.0.0.1,10.0.0.0/8`），仅允许这些来源提供 `X-Forwarded-For` / `X-Real-IP`、`X-Forwarded-Host` / `X-Forwarded-Proto` 与反向代理认证请求头。 |
| `ONZOKU_CORS_ALLOWED_ORIGINS` | `*` *(空)* | 以逗号分隔的允许 CORS 来源（如 `https://music.example.com,https://app.example.com`）。为空时返回 `Access-Control-Allow-Origin: *`；配置后仅回显匹配的 `Origin` 并附带 `Vary: Origin`。 |
| `ONZOKU_PROXY_AUTH_ENABLED` | `false` | 启用反向代理 SSO 请求头认证（如 Authelia、Authentik、Pomerium）。仅在直连对端 IP 匹配 `ONZOKU_TRUSTED_PROXIES` 且请求不含 `Authorization` 请求头时生效。 |
| `ONZOKU_PROXY_AUTH_HEADER` | `Remote-User` | 开启 `ONZOKU_PROXY_AUTH_ENABLED=true` 时，携带已认证用户名的请求头名称。 |
| `ONZOKU_PROXY_AUTH_AUTO_CREATE` | `false` | 当代理认证请求中的用户名尚不存在时，自动创建普通（非管理员）Onzoku 用户。 |
| `ONZOKU_DATA` | `./data` | 持久化数据目录。 |
| `ONZOKU_LIBRARIES` | — | 以逗号分隔的音乐媒体库根路径（如 `/music,/podcasts`）。 |
| `ONZOKU_DB` | `postgres` | 数据库引擎：`postgres` 或 `sqlite`。 |
| `ONZOKU_DB_DSN` | `postgres://onzoku:onzoku@localhost:5432/onzoku` | PostgreSQL 连接字符串（`ONZOKU_DB=postgres` 时必填）。 |
| `ONZOKU_PUBLIC_URL` | — | 对外公开基础 URL（`http://` 或 `https://`），用于公开分享、联邦、邀请链接与 Discord 按钮。 |
| `ONZOKU_MASTER_KEY` | 自动生成 | 用于加密存储密码与 Token 的 AES 密钥（16、24 或 32 字节原始密钥，或 64 位十六进制字符串）。未设置时自动在 `<data>/master.key`（权限 `0600`）生成并持久化 32 字节十六进制密钥。 |
| `ONZOKU_ADMIN_USER` | `admin` | 首次启动（用户表为空）时创建的初始管理员用户名。 |
| `ONZOKU_ADMIN_PASSWORD` | 随机生成 | 首次启动（用户表为空）时为初始管理员设置的密码。未设置时自动生成一次性随机强密码并输出至启动日志。 |
| `ONZOKU_WEB_DIR` | — | 指定自定义静态 Web 前端目录以替代内置的 Kikite Web SPA（同样支持智能缓存与 `.br`/`.gz` 预压缩附属文件）。 |

### 扫描、实时监听与音频

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_SCAN_WORKERS` | `NumCPU` | 媒体库并发扫描工作线程数（`>= 0`）。 |
| `ONZOKU_SCAN_BATCH` | `0` | 扫描器数据库批处理大小（`0` 表示自动决定）。 |
| `ONZOKU_SCAN_INTERVAL` | `0` | 定期扫描间隔秒数（`0` 表示禁用）。 |
| `ONZOKU_INOTIFY` | `false` | 旧版 Linux `inotify` 监听开关。 |
| `ONZOKU_WATCH` | `false` | 启用跨平台 `fsnotify` 实时媒体库目录监听，支持**目录级增量重扫**与**脏专辑终结**（无需每次改动都全库扫描）。 |
| `ONZOKU_WATCH_DEBOUNCE` | `5s` | 触发增量扫描前的防抖窗口（Go duration 格式，必须 `> 0`）。 |
| `ONZOKU_COMPUTE_REPLAYGAIN` | `true` | 当文件缺少 ReplayGain 标签时，通过 FFmpeg 自动计算 EBU R128 响度。 |
| `ONZOKU_FFMPEG_PATH` | `ffmpeg` | `ffmpeg` 可执行文件路径。 |
| `ONZOKU_TRANSCODE_WORKERS` | `NumCPU` | FFmpeg 并发转码工作线程数（最小值 `1`）。 |
| `ONZOKU_TRANS_CACHE_DIR` | `<data>/transcode` | 转码音频与 HLS 分片（`<transcode>/hls/`）缓存目录。 |
| `ONZOKU_TRANSCODE_REPLAYGAIN` | `off` *(空)* | FFmpeg 转码时默认应用的服务端 ReplayGain 模式：`off`/`none`、`track` 或 `album`（可通过请求参数 `?replayGain=` 按次覆盖）。 |
| `ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP` | `0` | ReplayGain 转码增益的前置放大偏移量（单位 dB，仍受峰值削波保护限制）。 |
| `ONZOKU_JUKEBOX_ENABLED` | `false` | 启用服务端 OpenSubsonic 点唱机控制器（`jukeboxControl.view`）。 |
| `ONZOKU_JUKEBOX_BACKEND` | — | 点唱机音频后端：`mpv`（通过 Unix Domain Socket JSON IPC 控制 `mpv`）或 `noop`（内存模拟后端）。 |
| `ONZOKU_MPV_PATH` | `mpv` | 当 `ONZOKU_JUKEBOX_BACKEND=mpv` 时使用的 `mpv` 可执行文件路径。 |
| `ONZOKU_TAGGER_PYTHON` | — | 预装了 `beets`、`pyacoustid` 与 `requests` 的 Python 解释器路径（官方 Docker 镜像默认为 `/opt/tagger-venv/bin/python`）。 |

### 上传、播客与缓存

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_UPLOAD_FOLDER` | `Uploads` | 上传落地目录（相对于媒体库根目录的路径或绝对路径）。 |
| `ONZOKU_UPLOAD_MAX_MB` | `500` | 单个上传文件最大体积，单位 MB（最小值 `1`）。 |
| `ONZOKU_UPLOAD_MAX_UNPACKED_MB` | `4096` | 压缩包解压后总大小上限，单位 MB（最小值 `1`；内置路径穿越 ZIP-slip 与压缩炸弹防护）。 |
| `ONZOKU_PODCAST_MAX_MB` | `500` | 播客单集最大下载体积，单位 MB（最小值 `1`）。 |
| `ONZOKU_PODCAST_REFRESH_INTERVAL` | `1h` | 后台自动刷新播客订阅源的间隔（Go duration 格式；`0` 表示关闭定时刷新，但手动 `refreshPodcasts.view` 仍可用）。配合按频道策略（`/rest/onzoku/podcasts/channel/config`）可自动下载最新单集并按 `keepLatest` 清理旧集。 |
| `ONZOKU_AUTH_CACHE_SIZE` | `1000` | 认证查询 LRU 缓存条目上限。 |
| `ONZOKU_METADATA_CACHE_SIZE` | `5000` | 元数据查询 LRU 缓存条目上限。 |
| `ONZOKU_COVER_CACHE_SIZE` | `512` | 封面图磁盘缓存上限，单位 MB（最小值 `1`）。 |
| `ONZOKU_TRANS_CACHE_SIZE` | `1024` | 转码（含 HLS）磁盘缓存上限，单位 MB（最小值 `1`）。 |

### 联邦、Webhook 与日志

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_FEDERATION` | `false` | 启用跨服务器联邦一起听会话。 |
| `ONZOKU_FEDERATION_ALLOW_PRIVATE` | `false` | 允许联邦对等服务器 URL 解析到私有/局域网 IP 段（仅在受信任局域网中关闭私有 IP SSRF 拦截）。 |
| `ONZOKU_FEDERATION_CACHE_MB` | `500` | 联邦音频与封面磁盘缓存上限，单位 MB（最小值 `1`）。 |
| `ONZOKU_WEBHOOKS_ALLOW_PRIVATE` | `false` | 允许出站 Webhook 目标解析到私有/RFC 1918 或回环 IP 段（仅在受信任局域网中关闭 Webhook 私有 IP SSRF 防护）。 |
| `ONZOKU_LOG_LEVEL` | `info` | 日志级别：`debug`、`info`、`warn` 或 `error`。 |
| `ONZOKU_LOG_FORMAT` | `text` | 日志输出格式：`text`（人类可读文本）或 `json`（结构化 JSON，便于 Loki/ELK/Datadog 采集）。 |
| `ONZOKU_LOG_MAX_SIZE_MB` | `25` | 单个活动日志文件触发按体积轮转前的最大体积，单位 MiB（设为 `0` 表示关闭按体积轮转）。 |
| `ONZOKU_LOG_MAX_BACKUPS` | `5` | 日志轮转时保留的历史备份文件数量上限（如 `onzoku.log.1` .. `.5`）。 |
| `ONZOKU_LOG_RING` | `5000` | 供 **Server Admin → Logs** 展示的内存环形日志缓冲区容量（最小值 `100`）。 |

### 第三方集成与歌词提供方

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_BASE` | — | 自定义 MusicBrainz API 基础 URL。 |
| `ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN` | `false` | 媒体库扫描后自动补全艺人简介与头像。 |
| `ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN` | `false` | 媒体库扫描后自动补全专辑元数据。 |
| `ONZOKU_MUSICBRAINZ_RATE` | `1` | MusicBrainz API 请求速率限制（请求数/秒，`>= 0`）。 |
| `ONZOKU_LISTENBRAINZ_BASE` | — | 自定义 ListenBrainz API 基础 URL。 |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | 镜像同步 ListenBrainz 播放历史。 |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | 媒体库扫描后触发 ListenBrainz 同步。 |
| `ONZOKU_LRCLIB_BASE` | — | 自定义 LRCLib API 基础 URL。 |
| `ONZOKU_LRARED_BASE` | — | 自定义 lrc.red API 基础 URL。 |
| `ONZOKU_NETEASE_BASE` | — | 自定义网易云音乐（NetEase Cloud Music）歌词 API 基础 URL。 |
| `ONZOKU_CAA_BASE` | — | 自定义 Cover Art Archive 基础 URL。 |

---

## JSON 配置文件（`config.json`）

所有启动选项均可通过 JSON 文件配置（参考仓库根目录的 [`config.example.json`](../../config.example.json)）。可通过 `--config /path/to/config.json` 或 `ONZOKU_CONFIG` 指定路径，或直接将 `config.json` 放在工作目录中。

---

## 实时运行时设置（`server_settings.json`）

管理员（`PermAdmin`）可在 **Kikite → Settings → Server admin → Settings**（`GET/POST /rest/onzoku/settings`）实时查看和修改以下配置，更改会持久化到 `<data>/server_settings.json`：

- `federationEnabled`、`federationAllowPrivate`、`federationCacheMB`
- `watchEnabled`、`watchDebounceSeconds`
- `scanInterval`（Go duration 字符串，如 `30m`、`6h`，留空或设为 `0` 表示禁用）
- `computeReplayGain`
- `uploadFolder`（必须为媒体库根目录内的相对路径）
- `logLevel`（`debug`、`info`、`warn`、`error`）
- `publicUrl`（`http://` 或 `https://` 基础 URL；清空后恢复使用 `X-Forwarded-Host` / `X-Forwarded-Proto` 兜底）

---

## 数据与缓存目录结构

除音乐媒体库文件与外部 PostgreSQL 数据库外，Onzoku 持久化的全部数据均存放在 `ONZOKU_DATA` 目录下（默认为 `./data`，Docker 中为 `/data`）：

```text
<data>/
├── onzoku.db              # SQLite 数据库（当 ONZOKU_DB=sqlite 时）
├── master.key             # 未设置 ONZOKU_MASTER_KEY 时自动生成的 32 字节十六进制 AES 密钥（0600）
├── server_settings.json   # 实时运行时设置覆盖文件
├── logs/
│   └── onzoku.log         # 轮转的服务器日志文件
├── transcode/             # 带容量上限的转码磁盘缓存（或由 ONZOKU_TRANS_CACHE_DIR 指定）
├── lyrics/                # 外部歌词查询磁盘缓存（<sha256>.txt）
├── covers/                # 封面图磁盘缓存
└── ...                    # 可选 Python 虚拟环境（sonic / tagger）与联邦缓存
```

> **主密钥备份警告：** 备份数据库时，请务必同时备份 `<data>/master.key`（或显式固定 `ONZOKU_MASTER_KEY`）。丢失主密钥将导致已加密的用户密码和第三方集成 Token（Discord、ListenBrainz）无法解密。

---

## 数据库引擎：PostgreSQL vs SQLite + 三元组索引搜索

Onzoku 在 PostgreSQL 与 SQLite 之间保持严格的**双库行为一致性**，并在两端都启用了**索引化三元组（Trigram）子串检索**以加速大型媒体库的模糊搜索：

- **PostgreSQL（`ONZOKU_DB=postgres`，默认）：** 推荐用于大型媒体库、高并发多用户串流及生产环境 Docker 部署。使用 **`pg_trgm`** 三元组索引结合 **`simple` / `unaccent`** 分词与重音归一化全文检索（`tsvector` + `ts_rank`，并带 `ILIKE` 兜底），表结构定义见 `internal/db/postgres/ddl.sql`。
- **SQLite（`ONZOKU_DB=sqlite`）：** 零依赖单文件数据库（位于 `<data>/onzoku.db`），默认启用 **WAL 模式**、独立的**读写连接池分离**（`ReadDB()` / `DB()`）、**FTS5 `trigram` 三元组索引**与 **256 MiB mmap**。编译时需开启 `-tags sqlite_fts5` 与 `CGO_ENABLED=1`。
  - **迁移前安全快照与 WAL 维护：** 在执行待处理的 SQLite Schema 迁移前，Onzoku 会自动通过 `VACUUM INTO` 生成迁移前安全快照（以便升级异常时回滚），并定期执行 WAL 检查点与维护，防止 `-wal` 文件无限膨胀。

---

## 请求链路追踪与 Panic 恢复

所有 HTTP 请求均经过全局中间件，提供开箱即用的可观测性与稳定性保障：
- **`X-Request-Id` 与 W3C `traceparent`：** 自动透传客户端或反向代理传入的 `X-Request-Id` 与 `traceparent`（若未提供则自动生成），并在响应头中回显，同时注入结构化日志上下文中以便跨服务排障。
- **Panic 恢复：** 全局恢复中间件捕获处理器内的意外 panic，将堆栈信息连同请求 ID 记录至日志并返回受控的 `500 Internal Server Error`，避免单个异常请求导致整个进程崩溃。

---

## FFmpeg 转码与线性 MP4/AAC 流媒体

Onzoku 使用 FFmpeg 执行按需音频转码，并将管理员维护的**转码配置（Transcode Profiles）**（`/rest/onzoku/transcodeProfile`）直接提供给 Kikite 等客户端使用。

### 支持的输出格式与编码器

| 格式 | FFmpeg 编码器 | 容器与流媒体参数 |
|---|---|---|
| `opus` | `libopus` | Ogg（`-page_duration 100000`） |
| `aac` | `aac` | 分片 MP4（`-movflags frag_keyframe+empty_moov+default_base_moof -frag_duration 1000000`） |
| `mp3` | `libmp3lame` | MP3 |
| `ogg` | `libvorbis` | Ogg（`-page_duration 100000`） |
| `flac` | `copy`（源文件为 FLAC 时）或 `flac` | FLAC |

### 为什么 MP4/AAC 需要 `-frag_duration 1000000`

由于纯音频转码移除了视频轨（`-vn`），仅靠 FFmpeg 的 `frag_keyframe` 参数无法按视频关键帧切分，会导致整首曲目被缓冲进单个巨大的 `moof` 盒中，进而引发线性 HTTP 播放时的回退寻址异常或卡顿。Onzoku 将 `-frag_duration 1000000`（1 秒，微秒计）与 `-movflags frag_keyframe+empty_moov+default_base_moof`、`-flush_packets 1` 搭配使用，确保在浏览器、移动端播放器与 `libmpv`/`ffmpeg` 客户端中都能实现平滑、低延迟的线性 MP4/AAC 串流。

### 服务端 ReplayGain 转码

Onzoku 可在 FFmpeg 转码阶段直接应用响度标准化（适用于 `stream.view`、`getTranscodeStream.view` 与 `hls.m3u8`）：

- **服务端默认策略：** 设置 `ONZOKU_TRANSCODE_REPLAYGAIN=track` 或 `album`（默认 `off`），并可通过 `ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP`（默认 `0`）配置额外的 dB 前置增益。
- **按请求覆盖：** 客户端可在流媒体、转码或 HLS 请求中附加 `?replayGain=track|album|off|none`。
- **兜底与峰值削波保护：** 若文件缺少首选增益标签（`track` 或 `album`），Onzoku 会自动回退到另一增益标签；当存在峰值元数据（`> 0`）时，实际应用的增益会被限制在 `-20 * log10(peak)` 以内以防数字削波。若增益极小（`|gain| < 0.01 dB`）则跳过滤镜。
- **缓存隔离：** 解析后的 ReplayGain 滤镜会写入转码缓存键（`|rg=<filter>`），确保开启与未开启 ReplayGain 的缓存互不冲突；启用音量滤镜时，FLAC 流也会自动绕过 `-c:a copy` 并重新编码为 FLAC。

### HLS 自适应流媒体

Onzoku 提供 **VOD HTTP Live Streaming（HLS）** 播放列表与 MPEG-TS 分片，支持自适应码率播放（需 `PermStream` 权限）：

- `GET/HEAD /rest/hls.m3u8?id=<trackId>[&bitRate=<kbps>...][&replayGain=track|album|off]`
  - **单个 `bitRate`（或省略，默认 `192` kbps）：** 使用 FFmpeg AAC 立体声（`-c:a aac -ac 2`，每段 `6s` 的 `.ts` 分片，码率限制在 `32`–`512` kbps 且不超过用户 `MaxBitRate`）生成并缓存 `#EXT-X-VERSION:3` VOD 媒体播放列表。同一变体的并发请求通过 singleflight 去重。
  - **多个 `bitRate` 参数**（例如 `bitRate=128&bitRate=256`，同时支持 `<kbps>@<res>` 语法）：返回 HLS **主播放列表（Master Playlist）**（`#EXT-X-STREAM-INF:BANDWIDTH=...,CODECS="mp4a.40.2"`），指向各码率的 `/rest/hls.m3u8` 变体列表，并保留 `replayGain` 与客户端鉴权凭据。
- `GET/HEAD /rest/hlsSegment.view?id=<trackId>&key=<key>&seg=seg_00000.ts` —— 提供已缓存的 `video/mp2t` 分片（`Cache-Control: private, max-age=3600`），并执行严格的分片文件名校验与目录边界约束。
- HLS 分片缓存在 `<transcode>/hls/<key>/` 下，与普通转码共享 `ONZOKU_TRANS_CACHE_SIZE` LRU 淘汰配额，并在曲目重新扫描时自动失效。

### 转码缓存与并发控制

- 并发转码数量受 `ONZOKU_TRANSCODE_WORKERS` 限制（默认为 `NumCPU`）。
- 完成的转码文件与 HLS 变体以原子写入方式存入 `ONZOKU_TRANS_CACHE_DIR`，当磁盘总占用超过 `ONZOKU_TRANS_CACHE_SIZE`（默认 `1024` MB）时按 LRU 策略自动清理。
- 管理员可通过 `/rest/onzoku/transcodeStats` 查看缓存占用，并通过 `/rest/onzoku/transcodeClear` 清空缓存。
