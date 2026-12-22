[English](../contracts.md) | **简体中文**

# Onzoku 领域契约

本文档记录 Onzoku 各核心子系统在迭代变更中必须持续遵守的权威行为不变量。配套一致性测试脚本位于 [`docs/conformance/`](../conformance/)。

---

## 1. 歌词解析与提供方规则

源码：`internal/server/lyrics_handlers.go`、`lyrics_providers.go`、`lyrics_prefs.go`、`lyrics_ttml.go`、`lyrics_netease.go`、`lyrics_sidecar.go`。

- **附属文件优先级、升级与来源保留**：位于音频文件同目录的本地附属文件（`.lrc`、`.lyricsfile.yaml`）会直接返回而不发起外部请求（除非通过 `skipStored` 或 trace 显式绕过）。当 `enhanced=true` 且本地附属文件仅包含逐行或纯文本歌词时，解析流程会继续查询逐字同步提供方（命中外部结果后自动写回附属文件，并在缓存的 `.lrc` 中**保留外部提供方来源信息**），同时将本地附属文件保留为兜底回退。
- **按用户优先级与分级逐字优先遍历**：提供方排序（`getLyricProviders` / `setLyricProviders`）按认证用户独立生效。默认顺序为：
  `lrclib:word → lrc.red:word → netease:word → embedded:line → lrclib:line → lrc.red:line → netease:line → embedded:plain → lrclib:plain`。
  单次请求对每个外部提供方最多查询一次，并受 **4 槽位信号量**节流（等待获取上限 `12s`，全满时施加 `250ms` 平滑节流，单次 HTTP 超时 `12s`）。经典模式（`enhanced=false`）跳过 `word` 级别；旧版非分级偏好会暂存非逐字结果作为兜底，同时继续遍历查找逐字同步。
- **各提供方查询与时长校验规则**：
  - **LRCLIB**：先调用 `/api/get`（`artist_name`、`track_name`、`album_name`、`duration`）；若返回 `404`，回退至 `/api/search` 并按精确标题、子串艺人匹配及 `|duration - trackDuration| ≤ 4s` 过滤。
  - **lrc.red**：**ISRC 优先**查询 `/s/<ISRC>.json`（12–13 位字母数字）。拒绝时长误差 `> 2s`（`|record - track| > 2`）的记录；除非用户启用了 `lrared_allow_by_model`，否则同样拒绝 `byModel: true` 记录（通过 `/s/<ISRC>.song.json` 检查）。未命中时回退至 `/search.json?q=<artist> <title>`，按精确标题 + 艺人 + `±2s` 时长排序。获取 LRC（清理内联逐字标记）、可选 `lyricsfile` YAML（`sync == "word"`）与可选 TTML。
  - **NetEase**：通过 EAPI（AES-ECB）调用 `cloudsearch/pc` + `song/lyric/v1`，按精确标题 + 艺人 + `±2s` 时长排序。优先采用 `yrc`（逐字同步）而非 `lrc`，将 YRC `(start,dur,0)` 时间轴转换为 LRC + `lyricsfile` YAML，并清理 JSON 元数据行、纯音乐提示（`纯音乐…`）以及前 `5s` 内的中英文制作人员行或 `Title - Artist` 标题行。
- **临时缓存升级与防污染**：磁盘缓存（`<data>/lyrics/<sha256>.txt`，键由艺人/标题/专辑 + 分级偏好签名 + `allowByModel` 组成）采用 `30d` 命中 TTL 与 `6h` 未命中 TTL。当 `enhanced=true` 命中非逐字缓存条目且其前存在已启用的 `word` 级别（且尚未标记 `EnhancedChecked`）时，将该缓存作为临时兜底并实时查询外部提供方；命中逐字同步则覆盖缓存，而仅返回逐行结果或发生瞬时超时的情况不得破坏逐字缓存升级资格（仅在逐字提供方干净完成查询后才标记 `EnhancedChecked`）。
- **TTML `agents[]` 与 `x-bg` 映射**：`parseTtml` 按声明顺序提取 `<ttm:agent>`、`<body|div|p>` 演唱者继承关系，以及按 `begin` 毫秒索引的 `<span ttm:role="x-bg">` 背景人声片段。当歌词行中出现 `≥ 2` 个归属演唱者时，填充 `StructuredLyrics.Agents`（首位为 `role: "main"`，其余为 `"voice"`），并为每条 `CueLine` 写入 `agentId`，对 `x-bg` 片段标记 `role: "bg"`。

---

## 2. 上传与重复上传去重契约

源码：`internal/server/upload_handlers.go`、`internal/scanner/match.go`、`internal/server/user_management_handlers.go`。

- **上传落地目录与用户专属媒体库**：
  - 默认落地目录为 `<library>/<UploadFolder>`（除非由 `ONZOKU_UPLOAD_FOLDER` 覆盖为相对或绝对路径，否则为 `Uploads`），自动创建子目录并注册数据库 `folder` 记录（`ensureUploadSubfolder`）。
  - `sid` 解析顺序：显式文件夹 ID（媒体库根目录重定向至落地目录；非管理员仅限个人上传库或落地目录内）→ 数字媒体库 ID → 首个可访问媒体库（按 ID 排序，不限公共或个人拥有）。
  - 支持用户专属上传媒体库（`library.user_id != ''`）：`/rest/onzoku/uploadLibrary`（`status|share|unshare`）通过 `user_library_access` 切换全局可见性（取消共享时主动驱逐其他用户的元数据缓存）。个人上传库在 `updateUser` 时强制并集保留、在 `deleteUser` 时删除；若已全局共享，新建用户会自动继承。
- **多文件、伴随附属文件与压缩包处理**：
  - 流式 multipart 上传接收 `file` 分段及可选的 `relativePath`（过滤目录穿越、绝对路径与盘符路径）、`batchId`、`batchComplete`。
  - 伴随附属文件（`.jpg`、`.jpeg`、`.png`、`.webp`、`.lrc`、`.txt`）直接写入并在批次结束时触发媒体库重扫（自动标签器关闭时）。
  - 支持的压缩格式：`.zip`、`.tar`、`.tar.gz`/`.tgz`、`.tar.bz2`/`.tbz2`（明确拒绝 `.tar.xz`/`.txz`）。压缩包先解压至暂存目录，执行 ZIP-slip 拒绝、跳过符号链接/硬链接与嵌套压缩包，并严格执行配额限制（最多 `10000` 条目、`500` 个文件、单文件不超过 `ONZOKU_UPLOAD_MAX_MB`、解压总量不超过 `ONZOKU_UPLOAD_MAX_UNPACKED_MB`）。
  - 当启用 Beets 自动标签器时，音频文件会先暂存并按批次（`30m` TTL）入队，而非立即直接入库。
- **重复上传去重顺序**：
  - 对于直接入库（以及在暂存目录中匹配的压缩包音频），`findUploadMatch` 在该媒体库上传根目录范围内按以下严格顺序查找匹配：
    1. **精确路径**：`candidate.Path == cleanDst`。
    2. **ISRC**：通过 `scanner.MatchTrackCandidate` 执行大小写不敏感匹配（多重命中时按专辑/文件目录消歧）。
    3. **MusicBrainz ID**：优先 Recording ID（带目录消歧），其次 Track ID。
    4. **目录 + 曲序位置**：`(albumDir or fileDir, disc, trackNumber)` 且小写专辑名匹配。
  - 命中已有曲目时保留原曲目 `ID`，原地替换 `cleanDst`（避免产生 `" (1)"` 后缀漂移）；若路径发生变化，则调用 `MoveTrack` 并清理旧文件及旧 `scan_file` 行。未命中时的文件名冲突则通过 `uniqueUploadPath` 分配 `name (N).ext`。

---

## 3. SQLite → Postgres 双库重写与一致性规则

源码：`internal/db/postgres/rewrite.go`、`internal/db/postgres/ddl.sql`、`internal/db/sqlite/000_core.sql`..`028_wave2b_ecosystem.sql`、`internal/db/parity_test.go`。

- **Schema 归属**：
  - **SQLite**：采用只增不改的编号迁移脚本（`000_core.sql`..`028_wave2b_ecosystem.sql`，由 `apply_schema.go` 按序执行）。新增迁移请命名为 `029_<name>.sql`；切勿修改已发布的迁移文件。
  - **PostgreSQL**：单一权威 DDL 位于 `internal/db/postgres/ddl.sql`。任何表结构、索引或仓储查询变更都必须同步更新两套引擎。
- **SQLite → Postgres 查询重写器（`rewrite.go`）**：共享仓储 SQL 统一采用 SQLite 方言编写，并在执行/预编译阶段实时转换：
  - **方言与占位符**：`IFNULL(` → `COALESCE(`，整型布尔条件（`starred`、`full_scan_in_progress`、`enabled`、`builtin` `= 1/0` → `TRUE/FALSE`），保留字表名 `user` → `"user"`，`LIMIT ?` / `OFFSET ?` → `?::bigint`，以及 `?` → `$1..$N`（跳过字符串字面量与已有 `$N` 序号）。
  - **FTS5 → Postgres 全文检索**：`WHERE text_content MATCH ?` / `ORDER BY rank` 重写为 `(tv @@ <per-token prefix tsquery> OR <escaped per-token ILIKE AND>)`，并按 `ts_rank(tv, ...) DESC` 排序。
  - **Upsert**：`INSERT OR REPLACE INTO` / `INSERT OR IGNORE INTO` 基于 `upsertPK` 表主键映射重写为 `ON CONFLICT (<pk>) DO UPDATE SET ...` / `DO NOTHING`。任何新增使用 upsert 的表都必须登记到 `upsertPK`。
- **SQLite WAL 读写连接池分离**：`internal/db/sqlite/sqlite.go` 在 WAL 模式下将写连接池（`DB()`）与读连接池（`ReadDB()`）隔离，避免并发读查询被写事务阻塞。
- **原子交互更新**：收藏（star）、评分与播放记录持久化（`repo_interactions.go`）均采用数据库原子更新，防止并发竞态导致的计数丢失。
- **一致性校验**：`TestRepoParity`（`internal/db/parity_test.go`）在设置了 `ONZOKU_PARITY_PG_DSN` 时会对 SQLite 与 PostgreSQL 执行完全相同的仓储测试套件，并断言归一化后的结果指纹完全一致。

---

## 4. 权限作用域（按用户 / 按媒体库 vs 服务器管理员）

源码：`internal/server/routes.go`、`tagger_handlers.go`、`tag_edit_handlers.go`、`sonic_handlers.go`、`integrations_handlers.go`、`lyrics_handlers.go`、`api_key_handlers.go`。

- **按用户作用域功能**（任意已认证用户可用，严格限定在调用者本人账号）：
  - 个人 API 密钥（`/rest/onzoku/apiKey`）、TV 配对审批（`/rest/onzoku/devicePair/approve`）、同步偏好设置（`/rest/onzoku/user/preferences`）、自助账号更新（`/rest/onzoku/user/account`）、自定义用户头像（`/rest/onzokuSetAvatar`、`/rest/onzokuDeleteAvatar`、`/api/avatar`）、Discord Gateway 在线状态与扫码登录（`/rest/onzoku/user/discord-presence`、`/rest/onzoku/discordPresence/*`）、按用户歌词源排序（`/rest/getLyricProviders`、`/rest/setLyricProviders`）、按用户共享播放列表访问控制（`/rest/onzokuPlaylistAccess`，仅所有者/管理员可变更）、章节查询（`/rest/onzokuGetChapters`）、个人播放记录导出/导入（`/rest/onzokuExportScrobbles`、`/rest/onzokuImportScrobbles`），以及个人 ListenBrainz 绑定/解绑/同步（`/rest/onzoku/integrations/listenBrainz/*`）。
- **按媒体库作用域功能**（任意已认证用户可用，基于调用者有权限访问的媒体库进行鉴权）：
  - Picard 风格打标队列（`/rest/onzoku/tagger/{status,queue,identify,reidentify,search,attach,apply,skip,delete}`）、现有媒体库安全重新打标入队（`/rest/onzoku/tagger/enqueue-library`）、自定义封面上传（`/rest/onzokuSetCoverArt`、`/rest/onzokuDeleteCoverArt`、`/api/coverArt`），以及现有媒体库直接标签编辑（`/rest/onzoku/tags/{song,album,artist}`）。标签器辅助脚本与路径模板中的多艺人标签统一以 `"; "` 分隔。
  - 按媒体库声学分析（`/rest/onzoku/sonic/{status,analyze}`）以及带实时进度的按媒体库 MusicBrainz 艺人/专辑信息补全（`/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`）。
- **仅管理员（`PermAdmin`）**：
  - 服务器全局运行时配置（`/rest/onzoku/settings`、`/rest/onzoku/server`、`/rest/onzoku/logs*`、`/rest/onzoku/library`）、SQLite 热备份（`/rest/onzokuAdminBackup`）、媒体库健康检查（`/rest/onzokuLibraryHealth`）、后台歌词预取（`/rest/onzokuLyricsPrefetch*`）、出站 Webhook（`/rest/onzokuWebhooks`、`/rest/onzokuWebhookTest`）、用户管理与一次性邀请/重置链接、转码配置变更与缓存清理，以及后端 Python 虚拟环境安装与配置（`/rest/onzoku/tagger/{install,uninstall,config,previewPath}`、`/rest/onzoku/sonic/{install,uninstall,config,stop}`）。

---

## 5. 一起听会话、访客访问与联邦路由

源码：`internal/server/shared_sessions.go`、`shared_sessions_handlers.go`、`federated_sessions.go`、`session_page_handlers.go`。

- **隐私保护的 `GET /session/<CODE>` URI 跳转页**：
  - 从不查询 `sharedSessions` 或数据库，杜绝未认证访问者探测会话是否存在、房主身份或曲目元数据。
  - 通过 `<meta http-equiv="refresh">` 即时跳转至 `kikite://session/<CODE>?server=<url>`，并提供 **Open in Kikite**、条件显示的 **Open in Web App**（`?web=1`）以及 **Download Kikite** 引导。
  - 强制输出严格隐私与安全头：`Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Robots-Tag: noindex, nofollow`、`X-Frame-Options: SAMEORIGIN` 以及严格 `Content-Security-Policy`。
- **临时访客一起听**：
  - 未认证访客的会话生命周期与媒体接口位于 `/rest/onzoku/sessions/guest/{join,leave,state,command,events,stream,track,coverArt,lyrics}`，受房主可配置的访客权限与访客会话令牌约束。
- **联邦对等节点曲目路由（`/rest/onzoku/sessions/peer/{track,stream,coverArt,lyrics}`）**：
  - 通过 `X-Onzoku-Session-Token` 认证，并受每会话独立的曲目/节点白名单约束。
  - 对出站节点 URL 强制执行 SSRF 校验；曲目归属本地服务器时执行零跳本地短路；支持房主中继代理，确保客座成员点播其归属服务器曲目时不会解析为 `"Unknown Track"`。
- **跨媒体库兜底、单调跳转/重播同步与 SSE 加固**：
  - **同服跨媒体库兜底**：当活跃会话成员拥有互不重叠的媒体库权限时，允许解析同一会话内其他成员入队曲目的元数据、音频流、封面图与歌词。
  - **单调 `SeekRevision`（跳转、同曲重播与循环同步）**：`SharedSession` 维护单调递增的 `SeekRevision`（同步传播至联邦镜像），在显式 `seek` **以及** `jump`（指向 `CurrentIndex`）、`next`（单曲队列在 `repeatMode=all` 下循环回绕）或 `previous`（位于索引 `0` 或单曲 `repeatMode=all` 回绕）导致当前曲目从 `0:00` 重启时递增。客户端仅在 `SeekRevision` 递增时执行曲内重定位，避免心跳/漂移造成的卡顿，同时保持同曲重播与循环同步；纯元数据指令不触碰播放时钟。
  - **原地 `Create` 归属标记**：通过 `Create` 更新现有会话时设置 `sess.LastCommandDeviceID = deviceID`，避免其他设备将其误判为自身回声。
  - **SSE 代理加固**：认证端（`/rest/onzoku/sessions/events`）与访客端（`/rest/onzoku/sessions/guest/events`）SSE 处理器均输出 `Cache-Control: no-cache, no-transform`、`Content-Encoding: identity` 与 `X-Accel-Buffering: no`。

---

## 6. Discord Gateway 状态、OpenSubsonic、Sonic 与流媒体不变量

源码：`internal/server/discord_presence_handlers.go`、`internal/server/browsing_handlers.go`、`internal/server/hls.go`、`internal/server/transcode_stream.go`、`internal/transcode/`、`internal/integrations/listenbrainz.go`、`internal/sonic/cache.go`。

- **Discord Gateway 在线状态**：
  - 在服务端状态更新中规范格式化多艺人曲目。
  - 当可分享会话部署在公网 `https://` 地址上时，推送 Gateway `buttons` + `metadata.button_urls`（**「Join Listen-Along」**），包括已开启 `showInDiscordRpc` + `allowOthers` 但尚无第二位听众的单人房主。
  - 通过 `publicCover.view` 签发并解析联邦一起听封面缩略图；专辑封面缺失时在 `buildDiscordTrackState` 中回退至碟片封面；后台会话同步未显式设置 `PublicURL` 时回退至反向代理观测到的公网基础 URL；绝不将瞬时 MusicBrainz/Cover Art Archive 错误缓存为空。
- **OpenSubsonic、ListenBrainz 与声学相似度**：
  - `getTopSongs`：当艺人拥有 MusicBrainz Artist ID 时，查询 ListenBrainz `/1/popularity/top-recordings-for-artist/{mbid}`（`6h` TTL 缓存，最大 `2048` 条，`5s` 超时），按 Recording MBID 优先、标准化标题其次匹配可访问本地曲目并保持全局热度排序；自动回退至本地播放次数 + 专辑顺序补齐，上限 **5,000 首**。
  - `getSimilarSongs` / `getSimilarSongs2` 与 `getArtistInfo` / `getArtistInfo2`：启用 Sonic 或 `analyzed > 0` 时声明 `sonicSimilarity`（`v1`）。单曲相似度优先采用 `CorpusCache` 声学近邻并结合 ListenBrainz Labs `similar-recordings` 印证，其次回退至元数据/流派；相似艺人与按艺人 ID 查询的 `getSimilarSongs` 使用艺人声学质心（`CorpusCache.SimilarArtists` / `SimilarTracksForArtist`）。
  - `artistImageUrl` 在 `getArtists`、`getArtist`、`getArtistInfo`、`getArtistInfo2`（含 `similarArtist`）、`search`/`search2`/`search3` 及 `getStarred`/`getStarred2` 中始终解析为完整绝对 `http(s)://...` URL，并保留已有外部链接。
  - `getIndexes` 与 `getArtists` 在排序与分组时忽略前导 `"The "` 冠词。
- **转码、ReplayGain 与 HLS 自适应流媒体**：
  - 分片 MP4/AAC FFmpeg 转码始终附带 `-frag_duration 1000000` 以保障平滑线性串流播放。
  - **服务端 ReplayGain 转码**：通过 `ONZOKU_TRANSCODE_REPLAYGAIN` / `?replayGain=track|album|off|none` 与 `ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP` 在 `stream.view`、`getTranscodeStream.view` 与 `hls.m3u8` 上应用 FFmpeg `-af volume=<gain>dB`，支持曲目/专辑增益互为兜底、基于峰值（`-20*log10(peak)`）限幅防止削波、将 `|rg=<filter>` 写入缓存键，并在启用滤镜时绕过 FLAC `-c:a copy`。
  - **HLS VOD 流媒体（`PermStream`）**：`/rest/hls.m3u8` 生成单码率缓存 VOD 播放列表（通过 `/rest/hlsSegment.view` 分发 `6s` AAC 立体声 `.ts` 分片，singleflight 去重，`32`–`512` kbps 且受用户 `MaxBitRate` 上限约束），或在重复指定 `bitRate` 时返回多码率主播放列表；缓存于 `<transcode>/hls/<key>/`，共享 LRU 淘汰配额并在曲目重扫时自动失效。
  - 全面兼容第三方 OpenSubsonic 客户端：`search3`、XML 序列化、MIME Content-Type、相对/曲目路径、点唱机模式（`mpv` IPC / `noop`）、`getIndexes`、转码决策/流以及 `getNowPlaying`。

---

## 7. 运维监控、受信任代理、认证、智能播放列表与 M3U8

源码：`internal/server/ops_handlers.go`、`internal/server/library_health_handlers.go`、`internal/server/middleware.go`、`internal/server/sharing_handlers.go`、`internal/config/config.go`、`internal/server/smart_playlist_handlers.go`、`internal/server/playlists_handlers.go`、`internal/sonic/cache.go`。

- **运维与可观测性端点**（免认证，`Cache-Control: no-store`）：
  - `GET /healthz`：轻量级存活检查，返回 `{"status": "ok"}`。
  - `GET /readyz`：就绪检查，验证数据库初始化状态、`bgCtx` 未进入关闭流程，并对写连接池（`DB()`）与读连接池（`ReadDB()`）执行 `PingContext`（`2s` 超时）。
  - `GET /metrics`：Prometheus 文本指标（`text/plain; version=0.0.4`），报告运行时间、`activeStreams`、转码缓存统计、媒体库数量、扫描器状态、Sonic 分析进度、`CorpusCache` 命中/未命中/作用域统计、`onzoku_scrobble_outbox_pending`、Otter 内存缓存指标（`auth`/`metadata`/`images`）、HTTP 请求计数与延迟直方图（`onzoku_http_request_duration_seconds`），以及数据库读写连接池指标。
- **SQLite 热备份与媒体库健康检查（`PermAdmin`）**：
  - `POST /rest/onzokuAdminBackup`（`/api/admin/backup`）执行 `VACUUM INTO` 流式输出一致性 SQLite 快照（`application/x-sqlite3`）；在 PostgreSQL 下返回错误。
  - `GET /rest/onzokuLibraryHealth`（`/api/admin/libraryHealth`，`limit` 范围 `1..500`，默认 `100`）审计缺失文件、重复曲目组、缺失封面、缺失 ReplayGain、缺失声学向量以及基础元数据不完整的曲目。
- **受信任代理、代理认证与 CORS**：
  - `ONZOKU_TRUSTED_PROXIES` 统一控制 `X-Forwarded-For` / `X-Real-IP` 客户端 IP 提取、`X-Forwarded-Host` / `X-Forwarded-Proto` 公网基础 URL 解析以及反向代理请求头认证（`ONZOKU_PROXY_AUTH_ENABLED`、`ONZOKU_PROXY_AUTH_HEADER` 默认 `Remote-User`、`ONZOKU_PROXY_AUTH_AUTO_CREATE`，且仅在请求不含 `Authorization` 请求头时生效）。
  - `ONZOKU_CORS_ALLOWED_ORIGINS` 将 `Access-Control-Allow-Origin` 限制为配置的白名单来源（回显匹配的 `Origin` 并附带 `Vary: Origin`），而非通配符 `*`。
- **智能播放列表、嵌套规则组与实时预览**：
  - 支持丰富的规则字段（`genre`、`artist`、`album`、`title`、`label`、`explicitStatus`、`mood`、`format`、`year`、`playCount`、`rating`、`bitrate`、`sampleRate`、`bitDepth`、`libraryId`、`duration`、`bpm`、`energy`、`brightness`、`lossless`、`hasLyrics`、`inPlaylist`、`notInPlaylist`、`starred`、`neverPlayed`、`addedWithinDays`、`playedWithinDays`）、文本/数值操作符以及嵌套 AND/OR 规则组。
  - `POST /rest/onzoku/smartPlaylist/preview` 按需评估草稿规则（`sampleLimit` 上限 `100`，默认 `20`）并返回 `{"totalCount", "sampleTracks"}`。
- **M3U8 播放列表导入与导出（`PermPlaylist`）**：
  - `GET /rest/onzoku/playlist/export.m3u8` 将普通播放列表或 `smart:<id>` 导出为 `#EXTM3U`（`application/vnd.apple.mpegurl`），包含 `#PLAYLIST:`、`#EXTINF:` 与相对于媒体库的路径。
  - `POST /rest/onzoku/playlist/import.m3u8` 接受 JSON 或 multipart 表单字段（`file`/`playlist`/`m3u`/`m3u8`），以 `replace` 或 `append` 模式导入至新建或现有普通播放列表（拒绝写入 `smart:` 目标 ID）。

---

## 8. TV / 设备二维码配对契约

源码：`internal/server/device_pair_handlers.go`、`internal/server/routes.go`、`internal/server/middleware.go`。

- **会话创建（`POST /rest/onzoku/devicePair/start`）**：
  - 免认证接口（`Cache-Control: no-store`，最大请求体 `4 KiB`），按客户端 IP 限流（`20` 次 / `1m`），并发活跃配对条目上限 `512`（容量检查前自动清理过期会话）。
  - 使用防混淆字符集 `ABCDEFGHJKLMNPQRSTUVWXYZ23456789` 生成 6 位配对码（格式化为 `XXX-XXX`，TTL `10m`）与 32 字节随机十六进制 `pollToken`。
  - 净化 `deviceName`（支持 JSON、表单或查询参数；过滤控制字符，最长 `128` 个字符，默认 `"Kikite TV"`）。
  - 返回 `code`、`pollToken`、`expiresAt`（Unix 毫秒时间戳）与 `approveUrl`（`<publicBase>/pair/<CODE>`）。
- **轮询与一次性密钥下发（`GET /rest/onzoku/devicePair/poll`）**：
  - 免认证接口（`Cache-Control: no-store`），按客户端 IP 限流（`120` 次 / `1m`）。
  - 等待审批时返回 `{"status": "pending", "expiresAt": ...}`；缺失、为空或超过 `expiresAt` 时返回 `{"status": "expired"}`。
  - 审批通过后的首次轮询返回 `{"status": "approved", "username", "apiKey", "label", "serverName": "Onzoku"}`，并**立即清空 `apiKey` 且删除该配对条目**，确保密钥仅下发一次。
- **认证审批（`POST /rest/onzoku/devicePair/approve`，`PermNone`）**：
  - 标准化 `code`（移除连字符和空白并转大写），支持通过可选 `deviceName` 覆盖 API 密钥标签。
  - 通过 `approving` 并发互斥保护（`beginApprove` / `completeApprove` / `abortApprove`）使并发审批返回 `409 Conflict`（不存在或已过期返回 `404 Not Found`），为当前登录用户生成个人 `db.APIKeyModel`，并在完成阶段与过期发生竞态时自动回滚数据库密钥。
- **隐私保护 `GET / HEAD /pair/{code}` 落地页与日志脱敏**：
  - 绝不查询 `devicePair` 状态或数据库，防止配对码存在性探测；格式非法的配对码返回 `400 Bad Request`。
  - 强制返回 `Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Frame-Options: SAMEORIGIN`、`X-Robots-Tag: noindex, nofollow` 与严格 `Content-Security-Policy`，展示 `kikite://pair/<CODE>?server=...` 深链与手动 **Settings → Server & Account → Pair a TV / Device** 指引。
  - 访问日志将 `/pair/<CODE>` 自动脱敏为 `/pair/***`，并同步脱敏 `pollToken` 查询参数。

---

## 9. 出站 Webhook、章节/M3U 同步与 Picard 风格标签器

源码：`internal/webhooks/dispatcher.go`、`internal/server/webhooks_handlers.go`、`internal/scanner/{m3u_sync.go,cue.go,chapters.go}`、`internal/server/chapters_handlers.go`、`internal/tagger/{cluster.go,manager.go,helper.py,types.go}`、`internal/server/tagger_handlers.go`。

- **出站 Webhook（`PermAdmin`）**：
  - 支持事件：`scan.completed`、`upload.completed`、`podcast.downloaded`、`scrobble.created`、`session.created`，以及通过 `/rest/onzokuWebhookTest` 或 `POST /api/admin/webhooks/{id}/test` 同步发出的 `webhook.test`。
  - 异步有界调度器（`256` 队列、`2` 工作线程、`10s` 超时、最多 `3` 次尝试、`500ms` 起步指数退避；重试 `5xx` 与 `429`）。
  - 配置 `secret` 时计算 `X-Onzoku-Signature: sha256=<hmac-sha256-hex>`（只写字段；API 返回 `hasSecret`），附带 `X-Onzoku-Event` 与 `X-Onzoku-Delivery`，默认拦截私有/回环/链路本地 IP（除非开启 `ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true`）。
- **自动 M3U 同步与 `.cue`/`.m4b` 章节**：
  - 扫描器发现媒体库内的 `.m3u`/`.m3u8` 文件并同步为确定性 `m3u-<hash>` 播放列表（通过 `source_path` 追踪），源文件被删除时自动清理孤立播放列表。
  - 扫描器解析 `.cue` 分轨表（`source: "cue"`），并对 `.m4b` 文件调用 `ffprobe -show_chapters`（`source: "embedded"`，10s 超时，缺少 `ffprobe` 时优雅跳过），存入 `media_chapters` 并通过 `GET /rest/onzokuGetChapters`（`/api/tracks/chapters`）提供查询。
- **Picard 风格 AcoustID + MusicBrainz 标签器**：
  - 结合内嵌标签与目录/文件名启发式规则，将上传或媒体库入队曲目（`enqueue-library`）聚类为专辑集群与单曲。
  - 生成包含逐曲目前后差异对比（`sourcePath`、`before`、`after`、`destPath`、`distance`）的交互式 `Candidate` 列表。
  - 支持 `POST /rest/onzoku/tagger/reidentify`（含 `splitSingles: true`）、`POST /rest/onzoku/tagger/search`（文本搜索或直接 MBID/URL 查询）、`POST /rest/onzoku/tagger/attach`（搜索候选或直接 MusicBrainz Release/Recording ID/URL 绑定），以及在 `POST /rest/onzoku/tagger/apply` 时应用逐曲目手动 `overrides[]`。
