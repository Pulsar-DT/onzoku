[English](../troubleshooting-and-faq.md) | **简体中文**

# 故障排查与常见问题

---

## 反向代理、SSE 与网络

### 在 Nginx / 反向代理后，实时同步或一起听状态卡住、频繁断开
按用户实时事件流（`/rest/onzoku/events`）与一起听会话（`/rest/onzoku/sessions/events`、`/rest/onzoku/sessions/guest/events`）均使用长连接 **Server-Sent Events（SSE）**。虽然 Onzoku 会自动发送 `Cache-Control: no-cache, no-transform`、`Content-Encoding: identity` 与 `X-Accel-Buffering: no`，但如果反向代理仍然缓冲响应或读取超时过短，实时事件仍可能卡顿或断流：
- 在 **Nginx** 中，请配置 `proxy_buffering off;`、`proxy_cache off;`、`proxy_http_version 1.1;` 与 `proxy_read_timeout 3600s;`。
- 在 **Caddy** 中，标准 `reverse_proxy` 开箱即支持无缓冲流式传输。
- 若在 Onzoku 前端使用了 **Cloudflare** 或其他 CDN 代理，请留意 100 秒连接超时与 100 MB 上传体积限制，避免长连接或大文件上传被中途截断。

### 在反向代理后分享链接、`artistImageUrl`、代理 SSO 或限流 IP 异常
请设置 `ONZOKU_PUBLIC_URL=https://music.example.com`（或在 **Kikite → Settings → Server & Account → Server admin → Settings** 中在线配置 **Public URL**）。

自 `v0.0.49` 起，Onzoku **仅在**直连对端 IP 匹配 **`ONZOKU_TRUSTED_PROXIES`**（逗号分隔的 IP 或 CIDR，例如 `127.0.0.1,10.0.0.0/8,172.16.0.0/12`）时，才会信任 `X-Forwarded-Proto`、`X-Forwarded-Host`、`X-Forwarded-For`、`X-Real-IP` 以及反向代理认证头（`ONZOKU_PROXY_AUTH_HEADER`）。在反向代理后部署时请务必配置 `ONZOKU_TRUSTED_PROXIES`，以确保客户端真实 IP、自动观测公网地址与可选的代理 SSO 均安全生效。

### 健康检查与 Prometheus 监控
Onzoku 提供免认证的运维端点，方便编排器与监控栈对接：
- `GET /healthz` —— 存活探针（`200 OK`）
- `GET /readyz` —— 就绪探针（同时检测数据库读写连接池；关机或数据库异常时返回 `503`）
- `GET /metrics` —— Prometheus 文本格式指标（`text/plain; version=0.0.4`），涵盖活跃流数量、转码缓存、媒体库计数、扫描器、声学分析器、`CorpusCache`、Otter 内存缓存（`auth`/`metadata`/`images`）、HTTP 请求计数与延迟直方图、数据库读写连接池状态以及 `onzoku_scrobble_outbox_pending`

### 上传大文件或压缩包报 HTTP 413 错误
请同时检查以下两处限制：
1. 反向代理请求体上限（例如 Nginx 的 `client_max_body_size 512m;`）。
2. Onzoku 的 `ONZOKU_UPLOAD_MAX_MB`（默认 `500`）与 `ONZOKU_UPLOAD_MAX_UNPACKED_MB`（默认 `4096`）。

---

## FFmpeg 与转码诊断

### 转码、`.m4b` 章节或 ReplayGain 报 "executable file not found"
Onzoku 需要在 `PATH` 中找到 `ffmpeg`（以及用于 `.m4b` 内嵌有声书章节的 `ffprobe`），或通过 `ONZOKU_FFMPEG_PATH` 指定路径。官方 Docker 镜像已内置 `ffmpeg` 与 `ffprobe`；原生二进制部署请使用系统包管理器安装 FFmpeg，并运行 `ffmpeg -version && ffprobe -version` 确认可用。

### MP4 / AAC 转码在部分播放器上卡顿或播放失败
请确保使用较新的 Onzoku 版本（`v0.0.38`+）。Onzoku 会为纯音频 MP4/AAC 流附加 `-movflags frag_keyframe+empty_moov+default_base_moof -frag_duration 1000000`，让 FFmpeg 输出约 1 秒的分片以实现平滑线性播放。如果你是从旧版本升级而来，请前往 **Kikite → Settings → Server & Account → Server admin → Transcoding** 点击 **Clear Cache**（对应 `/rest/onzoku/transcodeClear`）清理旧缓存。

### `<data>/transcode` 目录磁盘占用持续增长
转码缓存总大小（包含 `<data>/transcode/hls/` 下的 HLS 自适应分片目录）受 `ONZOKU_TRANS_CACHE_SIZE`（默认 `1024` MB）上限控制并按 LRU 自动淘汰。如果磁盘空间紧张，可调小该值，或在 **Kikite → Server admin → Transcoding**（`/rest/onzoku/transcodeStats` 与 `/rest/onzoku/transcodeClear`）查看文件数/占用体积并手动清空。

---

## 权限与媒体库访问

### Docker 容器启动时在 `/data` 报 "permission denied" 并退出
官方容器默认以非 root 用户 `onzoku`（`1000:1000`）运行。若你将宿主机目录绑定挂载到 `/data`，请执行：
```bash
mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data
```
或在 `docker-compose.yml` 中显式设置 `user: "${UID}:${GID}"`。

### 上传、保存 `.lrc` 附属文件或编辑标签时报只读文件系统错误
请检查 Docker 中 `/music` 的挂载配置。如果需要写入上传文件、`.lrc` 歌词附属文件、直接编辑标签（`/rest/onzoku/tags/*`）或 Beets 媒体库重新打标，请移除 `:ro` 只读标志。

### 普通用户操作某功能时遇到 "Forbidden"
- 在 **Server Admin → Users** 中确认该用户已被授予目标媒体库的访问权限。
- 确认用户具备对应的 Subsonic 角色标志（上传需 `UploadRole`，普通/智能播放列表需 `PlaylistRole`，公开分享需 `ShareRole`，音频串流需 `StreamRole`，原始下载需 `DownloadRole`）。
- 请注意：服务器全局设置、用户创建、转码配置编辑与 Python 虚拟环境安装仍仅限 `PermAdmin`；而个人 API 密钥、偏好设置、Discord 状态、ListenBrainz、歌词优先级以及按媒体库的打标/声学分析/MusicBrainz 工具均已对普通用户开放。

---

## 联邦与访客会话

### 跨服务器联邦一起听提示联邦未启用
联邦默认关闭。请设置 `ONZOKU_FEDERATION=true` 或在 **Kikite → Settings → Server admin → Settings** 中在线开启 **Federation**。双方服务器均需通过 HTTPS 可达（或在受信任私网中启用 `ONZOKU_FEDERATION_ALLOW_PRIVATE=true`）。

### 局域网 / 私有网络中的联邦曲目无法加载
出于 SSRF 防护考虑，Onzoku 默认拦截指向私有/RFC 1918 与回环 IP 地址的出站节点请求。若所有联邦服务器均位于受信任的私有网络（例如 Tailscale 或家庭局域网），请设置 `ONZOKU_FEDERATION_ALLOW_PRIVATE=true`（或在 **Server Admin → Settings** 中开启）。

### 即使输入过期或拼写错误的加入码，`GET /session/<CODE>` 依然正常渲染页面
这是预期行为。URI 跳转页从不查询数据库或活跃会话，以防止未认证访问者探测会话加入码是否有效、房主是谁或当前播放曲目。实际校验仅在 Kikite 客户端连接会话接口时执行。

### 目标为局域网 / 本机服务的出站 Webhook 投递失败
出于 SSRF 防护，Onzoku 默认拦截发往私有/RFC 1918、回环与链路本地 IP 段的出站 Webhook 请求。如果你的 Webhook 接收端运行在受信任内网（例如 Home Assistant、n8n 或局域网容器），请设置 `ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true`（或在 `config.json` 中设置 `webhooks.allowPrivate: true`），再通过 `POST /rest/onzokuWebhookTest` 验证投递。

---

## 备份、健康检查与恢复

### 应该备份哪些数据与如何恢复？
1. **完整可校验备份归档包（SQLite 推荐）：**
   - 以管理员（`PermAdmin`）身份调用 `POST /rest/onzoku/admin/backup/bundle`（或 `POST /api/admin/backup/bundle`）。Onzoku 会自动打包一致性 SQLite `VACUUM INTO` 快照、`server_settings.json`、SHA-256 校验清单与主密钥指纹，输出单个 `.tar.gz` 归档包。
   - **校验与恢复：** 使用内置的 `onzoku restore` CLI：
     ```bash
     # 先离线校验完整性、校验和与主密钥是否匹配
     onzoku restore onzoku-backup.tar.gz --data-dir ./data --verify-only

     # 停止服务器后执行恢复
     onzoku restore onzoku-backup.tar.gz --data-dir ./data
     ```
2. **仅数据库备份：**
   - **PostgreSQL：** `pg_dump -U onzoku onzoku > onzoku.sql`
   - **SQLite（热备份）：** 调用 `POST /rest/onzokuAdminBackup`（或 `POST /api/admin/backup`）流式导出一致性 `.db` 快照。此外，Onzoku 在执行待处理的 SQLite Schema 迁移前会自动通过 `VACUUM INTO` 生成迁移前安全快照，并定期执行 WAL 检查点维护。
3. **主密钥（Master Key）：** 务必单独妥善备份 `<data>/master.key`（或保存 `ONZOKU_MASTER_KEY`）。缺少主密钥会导致恢复到新主机后，AES-GCM 加密的用户密码及 Discord / ListenBrainz 集成 Token 无法解密。
4. **运行时配置文件：** 备份 `<data>/server_settings.json`（以及使用到的 `config.json`）。
5. **音乐文件与附属文件：** 你的 `/music` 目录（包含 `.lrc` 附属文件与 `Uploads/`）。

*（`<data>/transcode`、`<data>/covers` 与 `<data>/lyrics` 中的缓存无需备份，系统会自动重建。）*

### 执行媒体库健康检查
管理员可随时调用 `GET /rest/onzokuLibraryHealth`（或 `GET /api/admin/libraryHealth`，`?limit=100`）审计媒体库质量，报告磁盘缺失文件、重复曲目组、缺失封面、缺失 ReplayGain 标签、缺失声学向量以及基础元数据不完整的曲目。

### 查看服务器日志、按体积轮转与请求追踪
- 在 **Kikite → Settings → Server admin → Logs**（`/rest/onzoku/logs`）实时查看日志。
- 通过 `/rest/onzoku/logs/download` 下载完整日志，或直接查阅 `<data>/logs/onzoku.log`。
- 支持按体积自动轮转（`ONZOKU_LOG_MAX_SIZE_MB`，默认 `25` MiB；`ONZOKU_LOG_MAX_BACKUPS`，默认保留 `5` 个备份文件）以及结构化 JSON 日志格式（`ONZOKU_LOG_FORMAT=json`）。
- 所有 HTTP 请求均自动附带并透传 `X-Request-Id` 与 W3C `traceparent` 请求头，并记录到日志中便于端到端追踪；未捕获的处理器 panic 会由全局恢复中间件安全拦截并记录堆栈。
- 可在 **Server Admin → Settings** 中在线临时将日志级别调整为 `debug`（无需重启）。
