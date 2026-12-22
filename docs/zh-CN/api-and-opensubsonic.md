[English](../api-and-opensubsonic.md) | **简体中文**

# API 与 OpenSubsonic

Onzoku 在 `/rest/*` 下完整实现了 **OpenSubsonic 1.16.1** 规范（每个接口均同时注册带 `.view` 与不带 `.view` 后缀两条路由），并在 `/rest/onzoku/*` 下提供了丰富的 Onzoku 专属扩展接口。

各子系统的权威行为不变量请参阅 **[领域契约](./contracts.md)**。

---

## OpenSubsonic 1.16.1 兼容性

### 声明的扩展能力（`getOpenSubsonicExtensions.view`）

Onzoku 通过 `/rest/getOpenSubsonicExtensions.view` 报告以下扩展支持：

| 扩展名 | 版本 | 说明 |
|---|---|---|
| `apiKeyAuthentication` | `1` | 使用个人 API 密钥认证（`apiKey=<key>`）。 |
| `formPost` | `1` | 所有 `/rest/*` 接口均支持 `application/x-www-form-urlencoded` POST 请求体。 |
| `getQuickPicks` | `1` | 个性化首页快速精选。 |
| `indexBasedQueue` | `1` | `getPlayQueueByIndex` / `savePlayQueueByIndex`。 |
| `lyricsTrace` | `1` | 歌词解析链路诊断追踪。 |
| `playbackReport` | `1` | 播放进度上报（`reportPlayback.view`）。 |
| `sharedSessions` | `1` | 实时一起听共享会话。 |
| `federatedSessions` | `1` | 开启 `ONZOKU_FEDERATION=true`（或实时 `federationEnabled`）时自动声明。 |
| `songLyrics` | `1, 2` | 结构化纯文本、逐行同步与逐字同步歌词（`getLyricsBySongId.view`）。 |
| `sonicSimilarity` | `1` | 当声学分析器已启用或至少分析过一首曲目时自动声明（`getSonicSimilarTracks.view`、`findSonicPath.view`、艺人/曲目声学相似度）。 |
| `transcodeOffset` | `1` | 支持带起播时间偏移的音频转码。 |
| `transcoding` | `1` | `getTranscodeDecision.view` 与 `getTranscodeStream.view`。 |
| `uploadLibrary` | `1` | 用户专属上传媒体库管理。 |
| `onzoku` | `1` | 服务器版本及扩展能力清单（`apiKey`、`integrations`、`library`、`logs`、`scan`、`server`、`settings`、`sharedSessions`、`transcodeProfile`、`transcodeStats`，开启联邦时包含 `federatedSessions`）。 |

### 重点 OpenSubsonic 增强特性

- **ListenBrainz / MusicBrainz `getTopSongs.view`（最高 5,000 首）：** 当艺人具备 MusicBrainz Artist ID 时，查询 ListenBrainz `/1/popularity/top-recordings-for-artist/{mbid}`（6 小时缓存），优先按 Recording MBID、其次按标准化标题匹配可访问的本地曲目；无匹配或未配置 MBID 时自动回退至本地播放次数并按专辑顺序补齐未播放曲目，最高支持 **5,000 首**。
- **HLS 自适应流媒体与 ReplayGain 转码：** `GET/HEAD /rest/hls.m3u8` 可返回单码率缓存 VOD 播放列表（`6s` AAC `.ts` 分片通过 `/rest/hlsSegment.view` 分发），或在重复传入多个 `bitRate` 时返回多码率主播放列表。`stream.view`、`getTranscodeStream.view` 与 `hls.m3u8` 均支持 `?replayGain=track|album|off|none`（覆盖 `ONZOKU_TRANSCODE_REPLAYGAIN`）并带峰值削波保护。
- **M3U 自动同步与 `.cue` / `.m4b` 章节：** 媒体库扫描自动同步目录中的 `.m3u`/`.m3u8` 播放列表，并提取 `.cue` 分轨表与 `.m4b` 有声书章节（`ffprobe`），通过 `/rest/onzokuGetChapters`（`/api/tracks/chapters`）对外提供。
- **忽略前导 `"The "` 冠词排序：** `getIndexes.view` 与 `getArtists.view` 在艺人排序和字母索引分组时忽略前导 `"The "`。
- **绝对地址 `artistImageUrl`：** 在 `getArtists`、`getArtist`、`getArtistInfo`、`getArtistInfo2`（含 `similarArtist`）、`search`/`search2`/`search3` 及 `getStarred`/`getStarred2` 中始终返回完整的 `http(s)://...` URL。
- **智能播放列表、实时预览与 M3U8 导入导出：** 通过 `/rest/onzoku/smartPlaylist` 创建的动态规则播放列表（支持嵌套 AND/OR 规则组，并可通过 `/rest/onzoku/smartPlaylist/preview` 实时预览）会无缝出现在标准 `getPlaylists.view` 与 `getPlaylist.view` 中，且支持 `.m3u8` 导出与导入。
- **公开分享与公开封面接口：** `/share/<id>`、`/rest/getShare.view`、`/rest/shareStream.view`、`/rest/shareLyrics.view` 与 `/rest/publicCover.view`。

---

## 自定义 `/rest/onzoku/*` 扩展接口总览

### 账号、偏好、配对与 API 密钥（按用户）

- `/rest/onzoku/apiKey` —— `action=create|list|revoke|delete` 管理个人 API 密钥（管理员可查看/管理全部用户）。
- **TV / 设备二维码配对：**
  - `POST /rest/onzoku/devicePair/start`（免认证，限流 `20/min`）—— 为 `deviceName`（默认 `"Kikite TV"`）发起有效期 `10m` 的配对会话，返回 `code`（`XXX-XXX`）、`pollToken`、`expiresAt`（Unix 毫秒时间戳）与 `approveUrl`（`/pair/<CODE>`）。
  - `GET /rest/onzoku/devicePair/poll`（免认证，限流 `120/min`）—— 轮询 `?pollToken=...`，返回 `status: "pending" | "expired" | "approved"`（批准后一次性下发 `username`、`apiKey`、`label` 与 `serverName`，随即销毁会话）。
  - `POST /rest/onzoku/devicePair/approve`（需认证 `PermNone`）—— 审批 `code`（可选覆盖 `deviceName` 标签）并为当前登录用户签发个人 API 密钥。
  - `GET / HEAD /pair/{code}` —— 隐私保护 HTML 落地页，展示 `kikite://pair/<CODE>?server=...` 深链与手动 **Settings → Server & Account → Pair a TV / Device** 指引。
- `/rest/onzoku/user/account` —— 自助修改用户名（`newUsername`）、密码与邮箱。
- `/rest/onzoku/user/preferences` —— 按用户同步客户端偏好设置。
- `/rest/onzoku/uploadLibrary` —— `status|share|unshare` 控制个人上传媒体库的可见性。
- `/rest/onzoku/stats` —— 个人听歌统计（`7d`、`30d`、`90d`、`365d`、`all`）。
- `/rest/onzoku/getQuickPicks` —— 个性化快速精选。
- `/rest/onzoku/smartPlaylist` —— 创建、编辑并计算动态规则播放列表（`PermPlaylist`）。
- `/rest/onzoku/smartPlaylist/preview` —— 实时评估草稿智能播放列表规则（含嵌套组），返回 `totalCount` 与 `sampleTracks`（`PermPlaylist`）。
- `/rest/onzoku/playlist/export.m3u8` 与 `/rest/onzoku/playlist/import.m3u8` —— 将普通或 `smart:<id>` 播放列表导出为 `.m3u8`，或以 `replace` / `append` 模式导入 M3U/M3U8 播放列表（`PermPlaylist`）。
- `/rest/onzokuPlaylistAccess`（及 `/api/playlists/access`）—— 查看或管理私密播放列表的按用户共享权限（`allowedUser`），无需将其全局公开（仅所有者或管理员可修改）。
- `/rest/onzokuGetChapters`（及 `/api/tracks/chapters`）—— 获取 `.cue` 分轨表与 `.m4b` 内嵌有声书章节（`?id=<trackId>` 或 `?trackId=...`）。
- `/rest/onzokuSetCoverArt`、`/rest/onzokuDeleteCoverArt`（及 `/api/coverArt`）—— 为专辑、艺人、播放列表上传或清除自定义 JPEG/PNG/WebP 封面（最大 10 MiB）。
- `/rest/onzokuSetAvatar`、`/rest/onzokuDeleteAvatar`（及 `/api/avatar`）—— 上传或清除自定义用户头像（最大 5 MiB）。
- `/rest/onzokuExportScrobbles`（`/api/scrobbles/export`，`?format=json|csv`）与 `/rest/onzokuImportScrobbles`（`/api/scrobbles/import`，最大 16 MiB）—— 个人播放记录导出与导入。

### 一起听、访客与联邦会话

- **已认证会话：** `/rest/onzoku/sessions`、`/rest/onzoku/sessions/{create,join,leave,command,events}`。
- **临时访客（免认证，受访客 Token 约束）：** `/rest/onzoku/sessions/guest/{join,leave,state,command,events,stream,track,coverArt,lyrics}`。
- **联邦对等节点曲目路由（`X-Onzoku-Session-Token`）：** `/rest/onzoku/sessions/peer/{track,stream,coverArt,lyrics}`。
- **URI 跳转页：** `GET /session/<CODE>`（支持 `?web=1` 回退至 Web 应用）。

### Discord 状态、Webhook 与外部集成

- **Discord Gateway 在线状态：** `/rest/onzoku/user/discord-presence`（别名 `/rest/onzoku/discordPresence`）、`/rest/onzoku/discordPresence/qr/{start,status,cancel}`。
- **出站 Webhook（`PermAdmin`）：** `/rest/onzokuWebhooks`、`/rest/onzokuWebhookTest` 以及 RESTful `/api/admin/webhooks[/{id}[/test]]` —— 支持 HMAC-SHA256 签名 Webhook 管理与同步测试投递。
- **集成状态与 ListenBrainz：** `/rest/onzoku/integrations`、`/rest/onzoku/integrations/listenBrainz/{link,unlink,sync}`。
- **MusicBrainz 补全（按媒体库）：** `/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`。

### 歌词、标签、Beets 与声学分析

- **歌词工具：** `/rest/getLyricProviders`、`/rest/setLyricProviders`、`/rest/onzoku/lyricsTrace`、`/rest/onzoku/lyrics/{raw,save,refetch}`。
- **后台歌词预取（`PermAdmin`）：** `/rest/onzokuLyricsPrefetch`、`/rest/onzokuLyricsPrefetchStatus`、`/api/admin/lyricsPrefetch`。
- **直接标签编辑器（按媒体库）：** `/rest/onzoku/tags/{song,album,artist}`。
- **Picard 风格 AcoustID + MusicBrainz 标签器（按媒体库）：** `/rest/onzoku/tagger/{status,queue,identify,reidentify,search,attach,apply,skip,delete,enqueue-library}`（交互端点同时映射于 `/api/tagger/{reidentify,search,attach}` 与 `/api/tagger/queue/{reidentify,search,attach}`）。
- **标签器管理（`PermAdmin`）：** `/rest/onzoku/tagger/{install,uninstall,config,previewPath}`。
- **声学分析器（按媒体库）：** `/rest/onzoku/sonic/{status,analyze}`，以及 `/rest/getSonicSimilarTracks.view` 与 `/rest/findSonicPath.view`。
- **声学分析管理（`PermAdmin`）：** `/rest/onzoku/sonic/{install,uninstall,config,stop}`（支持 `autoAnalyze`）。

### 运维监控与服务器管理接口

- `GET /healthz`、`GET /readyz`、`GET /metrics` —— 免认证存活探针、数据库读写连接池就绪探针，以及 Prometheus 监控指标（涵盖 Otter 缓存、HTTP 请求计数与延迟直方图、数据库读写池指标、scrobble 发件箱积压、转码缓存与 Sonic `CorpusCache`）。
- `POST /rest/onzokuAdminBackup`（及 `/api/admin/backup`，`PermAdmin`）—— 通过 `VACUUM INTO` 流式导出一致性 SQLite 热备份快照（`application/x-sqlite3`；PostgreSQL 部署请使用 `pg_dump`）。
- `GET /rest/onzokuLibraryHealth`（及 `/api/admin/libraryHealth`，`PermAdmin`，`?limit=1..500`）—— 媒体库健康检查，报告磁盘缺失文件、重复曲目组、缺失封面、缺失 ReplayGain、缺失声学向量以及关键标签不完整的曲目。
- `/rest/onzoku/server`（`PermAdmin`）—— 服务器健康状态、版本与运行时信息。
- `/rest/onzoku/settings` —— 读取与更新实时运行时设置（`server_settings.json`）。
- `/rest/onzoku/library` —— 管理音乐媒体库根目录。
- `/rest/onzoku/scan` —— 触发媒体库扫描（非管理员自动限定在其可访问的媒体库范围内）。
- `/rest/onzoku/transcodeProfile` —— 读取转码配置（所有用户）或创建/更新/删除配置（`PermAdmin`）。
- `/rest/onzoku/transcodeStats` 与 `/rest/onzoku/transcodeClear` —— 查看或清空转码缓存。
- `/rest/onzoku/logs` 与 `/rest/onzoku/logs/download` —— 查看内存环形缓冲区日志或下载完整日志文件。
- `/rest/onzoku/admin/users/invite` 与 `/rest/onzoku/admin/users/reset-link` —— 生成一次性邀请与密码重置 Token（通过 `/invite/<token>` 与 `/rest/onzoku/invite/{info,accept}` 核销）。

---

## 一致性测试套件

你可以运行 [`docs/conformance/`](../conformance/) 中的 OpenSubsonic 一致性脚本来验证正在运行的 Onzoku 实例：

```bash
ONZOKU_URL=http://localhost:4100 make conformance
```
