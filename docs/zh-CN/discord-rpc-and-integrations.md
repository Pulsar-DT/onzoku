[English](../discord-rpc-and-integrations.md) | **简体中文**

# Discord RPC、Webhook 与生态集成

Onzoku 原生内置了**服务端 Discord Gateway Rich Presence**、**HMAC-SHA256 签名出站 Webhook**、**多目标 ListenBrainz 兼容播放记录同步**（支持官方 ListenBrainz、Maloja、Koito 与自托管实例，以及全局艺人热门歌曲、Labs 相似度与播放记录导入导出）以及 **MusicBrainz / Cover Art Archive** 集成。

如需桌面端、直播推流或操作系统级配套集成（CLI 遥控、OBS 叠加层、KDE Plasma 媒体控制与桌面助手），请参阅 **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md)**。

---

## 服务端 Discord Gateway 在线状态

不同于仅限桌面端的本地 IPC Rich Presence，Onzoku 在服务端为**每个用户维护独立的 Discord Gateway 连接**。绑定完成后，无论你使用哪台设备播放（Android、iOS、CarPlay、Android Auto、Web、桌面端或第三方 Subsonic 客户端），你的 **「Listening to Kikite」** 状态都会自动实时更新。

### 绑定 Discord 账号

任意已认证用户均可在 **Kikite → Settings → Discord Presence** 或通过 API 独立配置自己的 Discord 状态（无需 `PermAdmin`）：

- **Discord 二维码远程扫码登录（推荐）：**
  - `POST /rest/onzoku/discordPresence/qr/start` —— 发起 Discord 远程认证二维码会话。
  - `GET /rest/onzoku/discordPresence/qr/status` —— 轮询扫码与确认状态直至绑定完成。
  - `POST /rest/onzoku/discordPresence/qr/cancel` —— 取消进行中的扫码流程。
- **直接管理 Token 与状态设置：**
  - `GET/POST/DELETE /rest/onzoku/user/discord-presence`（别名：`/rest/onzoku/discordPresence`）。

所有凭据在落盘前均使用 `ONZOKU_MASTER_KEY`（或自动生成的 `<data>/master.key`）进行 **AES-GCM** 加密，按用户保存在 `user_props` 中。

### Rich Presence 特性

- **多艺人 RPC 格式化：** 服务端推送播放状态时规范格式化多位合作艺人信息。
- **「Join Listen-Along」Gateway 按钮：** 当你在具有公网可达 `https://` 地址的服务器上创建可分享的一起听会话时，Onzoku 会自动附加指向 `https://<your-server>/session/<CODE>` 的 Discord Gateway `buttons` 与 `metadata.button_urls`。
  - 只要启用了 `showInDiscordRpc` 与 `allowOthers`，**单人房主**（尚无第二位听众加入时）即可立即展示加入按钮；多人同听时还会同步展示当前人数。
- **联邦 `publicCover.view` 封面缩略图与兜底：**
  - Onzoku 通过 `/rest/publicCover.view` 签发并提供封面缩略图，使 Discord 能够在不暴露私有凭据的前提下同时展示本地与联邦一起听曲目的专辑封面。
  - 当缺少专辑封面时，`buildDiscordTrackState` 会自动回退到**碟片封面（disc art）**。
  - 若未显式配置 `ONZOKU_PUBLIC_URL`，后台在线状态同步会自动回退到从 `X-Forwarded-Proto` + `X-Forwarded-Host` 观测到的反向代理公网基础 URL。
  - 临时的 MusicBrainz 或 Cover Art Archive 网络错误**绝不会被缓存为空结果**，以便后续请求自动恢复封面获取。

---

## 出站 Webhook

管理员（`PermAdmin`）可配置出站 HTTP Webhook，在服务器发生特定事件时实时通知外部自动化流水线、智能家居中枢、聊天机器人或配套服务。

### 支持的事件类型

| 事件 | 触发时机 |
|---|---|
| `scan.completed` | 媒体库扫描完成。 |
| `upload.completed` | 一批音频上传入库完成。 |
| `podcast.downloaded` | 播客单集下载完成。 |
| `scrobble.created` | 记录了一条新的曲目播放记录（scrobble）。 |
| `session.created` | 创建了新的共享一起听会话。 |
| `webhook.test` | 由 `/rest/onzokuWebhookTest` 或 `POST /api/admin/webhooks/{id}/test` 同步触发的测试事件。 |

### 管理接口（`PermAdmin`）

- **管理 Webhook：** `GET/POST/PUT/PATCH/DELETE /rest/onzokuWebhooks`（及 `.view` 后缀）或 RESTful 路径 `/api/admin/webhooks[/{id}]`（同时支持 `action=create|update|delete|test`）。
- **测试投递：** `POST /rest/onzokuWebhookTest`（及 `.view`）或 `POST /api/admin/webhooks/{id}/test` —— 向已保存的 Webhook `id` 或临时的 `url`/`secret` 同步发送一条 `webhook.test` 负载，并返回投递诊断信息（`deliveryId`、`event`、`url`、`statusCode`、`attempts`、`success`、`durationMs`、`error`）。

### 负载格式、HMAC-SHA256 签名与重试策略

每次 Webhook 均以 POST 发送标准 JSON 信封：

```json
{
  "id": "<delivery-uuid>",
  "event": "scan.completed",
  "timestamp": "2026-01-01T00:00:00Z",
  "data": { ... }
}
```

- **请求头：** 包含 `User-Agent: Onzoku-Webhooks/1.0`、`X-Onzoku-Event: <event>`、`X-Onzoku-Delivery: <delivery-uuid>`；配置了 `secret` 时还会附带基于原始请求体计算的 `X-Onzoku-Signature: sha256=<hmac-sha256-hex>`。密钥为只写字段（API 仅返回 `hasSecret: true/false`）。
- **异步调度与重试：** 投递由有界异步调度器执行（`256` 容量队列、`2` 个工作线程、单次请求 `10s` 超时、最多 `3` 次尝试，退避基准 `500ms` 指数退避）。仅对 HTTP `5xx` 与 `429` 重试，其他 `4xx` 视为终态错误。
- **SSRF 防护：** 默认拦截解析到私有/RFC 1918、回环或链路本地 IP 段的出站 Webhook 目标。若接收端位于受信任内网，请设置 `ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true`（或在 `config.json` 中设置 `webhooks.allowPrivate: true`）。

---

## 多目标 ListenBrainz 兼容 Scrobbling、热门歌曲与推荐

ListenBrainz 集成为**按用户独立配置** —— 任意已认证用户均可绑定自己的 ListenBrainz Token，并额外添加多个 **ListenBrainz 兼容同步目标**（如 **Maloja**、**Koito** 或自托管 ListenBrainz 实例），无需管理员权限：

- `GET /rest/onzoku/integrations` —— 查看当前用户与服务器的集成状态。
- `POST /rest/onzoku/integrations/listenBrainz/link` —— 绑定个人主 ListenBrainz 用户 Token（落盘使用 AES-GCM 加密）。
- `POST /rest/onzoku/integrations/listenBrainz/unlink` —— 解绑主 Token。
- `POST /rest/onzoku/integrations/listenBrainz/sync` —— 手动触发播放历史同步。
- `GET/POST/PUT/PATCH/DELETE /rest/onzoku/integrations/scrobbleTargets[/{id}]` —— 管理多个额外的 ListenBrainz 兼容 scrobble 目标（独立配置名称、兼容 API 基础 URL、AES-GCM 加密 Token 与启用开关；支持 Maloja、Koito 及任意实现 ListenBrainz `/1/submit-listens` 协议的自托管服务）。每次播放记录与“正在播放”状态都会通过发件箱可靠扇出至所有已启用的目标。
- `GET /rest/onzokuExportScrobbles`（`/api/scrobbles/export`）—— 以 `format=json` 或 `format=csv` 导出个人播放记录。
- `POST /rest/onzokuImportScrobbles`（`/api/scrobbles/import`）—— 导入个人播放记录（支持 JSON 或 CSV，最大 16 MiB）。

### 基于 MusicBrainz + ListenBrainz 的艺人热门歌曲（`getTopSongs.view`）

当客户端调用 `getTopSongs.view` 查询艺人热门歌曲（按 `id` 或 `artist`）时，Onzoku 按以下策略排序：

1. **ListenBrainz 全局热度（存在 MusicBrainz Artist ID 时）：** 查询 ListenBrainz `/1/popularity/top-recordings-for-artist/<artistMBID>`（内存缓存 **6 小时**，最多 2,048 条，`5s` 超时），优先按 **MusicBrainz Recording ID** 匹配调用者可访问的本地曲目，其次按标准化曲目标题兜底，并严格保持 ListenBrainz 全局热度顺序。
2. **本地兜底与专辑顺序补齐：** 若艺人没有 MusicBrainz Artist ID、ListenBrainz 返回错误/空结果，或未匹配到本地曲目，Onzoku 自动回退至**本地播放次数**排序，并按**专辑顺序**补齐尚未播放的曲目，最多返回 `count` 首（上限 **5,000 首**）。

### ListenBrainz Labs 相似录音与相似艺人

Onzoku 还会查询 **ListenBrainz Labs**（`https://labs.api.listenbrainz.org` 的 `similar-recordings/json` 与 `similar-artists/json`，缓存 6 小时，`5s` 超时），在 `getSimilarSongs.view` / `getSimilarSongs2.view` 中与声学向量及元数据评分协同印证，进一步提升相似歌曲推荐质量。

### 全局 ListenBrainz 环境变量

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_LISTENBRAINZ_BASE` | *(官方 API)* | 自定义默认 ListenBrainz 兼容 API 基础 URL（如 Maloja、Koito 或自托管 ListenBrainz 实例）。 |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | 镜像同步 ListenBrainz 播放历史。 |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | 媒体库扫描完成后自动触发 ListenBrainz 同步。 |

---

## MusicBrainz 元数据补全与 Cover Art Archive

Onzoku 使用 **MusicBrainz** 与 **Cover Art Archive（CAA）** 为媒体库补全艺人简介、艺人图片与专辑元数据。

### 按媒体库作用域补全与实时进度

任意已认证用户均可对有权限访问的媒体库触发 MusicBrainz 补全：

- `/rest/onzoku/integrations/musicBrainz/artistInfo` —— 补全艺人元数据与图片，并提供实时进度回报。
- `/rest/onzoku/integrations/musicBrainz/albumInfo` —— 补全专辑元数据与封面，并提供实时进度回报。

### 配置项

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_BASE` | *(官方 API)* | 自定义 MusicBrainz 镜像基础 URL。 |
| `ONZOKU_MUSICBRAINZ_RATE` | `1` | 请求速率限制（请求数/秒，默认 `1` req/s 以遵循 MusicBrainz 公共 API 规范）。 |
| `ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN` | `false` | 媒体库扫描后自动补全艺人信息。 |
| `ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN` | `false` | 媒体库扫描后自动补全专辑信息。 |
| `ONZOKU_CAA_BASE` | *(官方 API)* | 自定义 Cover Art Archive 基础 URL。 |
