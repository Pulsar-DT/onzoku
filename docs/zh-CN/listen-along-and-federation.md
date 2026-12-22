[English](../listen-along-and-federation.md) | **简体中文**

# 一起听与联邦

Onzoku 内置实时**共享一起听会话（Shared Listen-Along Sessions）**，支持多设备同步播放、同服多用户同听、**免账号临时访客加入**，以及**按需开启的跨服务器联邦同听**。

---

## 共享会话（同服务器）

已认证用户可通过 `/rest/onzoku/sessions/*` 创建并加入同步听歌房间：

- `GET /rest/onzoku/sessions` —— 列出当前用户可见的活跃会话。
- `POST /rest/onzoku/sessions/create` —— 创建新会话，生成加入码并配置房主权限。
- `POST /rest/onzoku/sessions/join` / `leave` —— 加入或离开活跃会话。
- `POST /rest/onzoku/sessions/command` —— 发送播放、队列或会话控制指令（`play`、`pause`、`seek`、`queue` 等）。
- `GET /rest/onzoku/sessions/events` —— 实时 **Server-Sent Events（SSE）** 事件流，持续推送会话状态更新。

### 同步播放、单调 `SeekRevision` 与 SSE 代理加固

- **自适应 RTT 测量定时起播（`startAtMs`）：** 会话会协调统一的目标起播时间戳，使所有听众以极低漂移同步开始播放。
- **单调递增 `SeekRevision`（显式跳转、同曲重播与循环同步）：** `SharedSession` 维护一个单调递增的 `SeekRevision` 计数器（并同步传播至联邦镜像会话）。它会在显式 `seek` 指令**以及**任何使当前曲目从 `0:00` 重新开始的 `jump`、`next`、`previous` 指令时递增 —— 包括跳转到当前索引、在索引 `0` 执行 `previous`，以及在 `repeatMode=all` 单曲队列下执行 `next`/`previous` 循环回绕。客户端仅在 `SeekRevision` 递增时才进行曲内重定位，彻底消除因心跳或漂移校验引起的抖动回跳，同时确保同曲重播与循环切换在所有节点间保持一致。纯元数据操作完全不触发播放时钟变动。
- **原地更新会话时的准确指令归属：** 通过 `Create` 原地更新现有会话时，会将 `LastCommandDeviceID` 设为发起设备的 ID，避免其他已连接设备误把该更新当作自身回声而跳过。
- **代理加固 SSE 流：** `/rest/onzoku/sessions/events` 与 `/rest/onzoku/sessions/guest/events` 均默认返回 `Cache-Control: no-cache, no-transform`、`Content-Encoding: identity` 与 `X-Accel-Buffering: no`，防止反向代理或 CDN 对实时事件进行缓冲或 gzip 转换。
- **同服务器跨媒体库兜底：** 若同一会话中的两名成员拥有互不重叠的媒体库权限，Onzoku 会自动放行活跃会话成员解析其他成员加入该会话队列中的曲目元数据、音频流、封面图与歌词。

---

## 临时访客一起听

房主可允许**在 Onzoku 服务器上没有账号**的听众通过分享链接或加入码临时加入会话。

未认证访客接口位于 `/rest/onzoku/sessions/guest/*`：

| 接口 | 用途 |
|---|---|
| `/rest/onzoku/sessions/guest/join` | 使用加入码加入可分享会话，获取限定作用域的访客会话 Token。 |
| `/rest/onzoku/sessions/guest/events` | 访客会话的实时 SSE 事件流。 |
| `/rest/onzoku/sessions/guest/state` | 拉取当前会话状态快照。 |
| `/rest/onzoku/sessions/guest/command` | 提交受允许的控制指令（受房主可配置的访客权限约束）。 |
| `/rest/onzoku/sessions/guest/leave` | 离开会话并立即吊销访客 Token。 |
| `/rest/onzoku/sessions/guest/stream` | 串流当前队列/正在播放的会话曲目。 |
| `/rest/onzoku/sessions/guest/track` | 获取会话内曲目的元数据。 |
| `/rest/onzoku/sessions/guest/coverArt` | 获取会话曲目的封面图。 |
| `/rest/onzoku/sessions/guest/lyrics` | 获取会话曲目的同步或纯文本歌词。 |

访客仅能访问其所加入的活跃会话中的曲目，无法浏览房主的媒体库或调用常规 OpenSubsonic 接口。

---

## 隐私保护的 `GET /session/<CODE>` URI 跳转页

当你分享一起听链接（或 Discord Rich Presence 附加 **「Join Listen-Along」** 按钮）时，链接指向：

```text
https://music.example.com/session/<CODE>
```

该跳转落地页（`internal/server/session_page_handlers.go`）严格遵循**隐私保护设计**：

- **零数据库与零会话探测：** 页面从不查询 `sharedSessions` 或数据库。未认证访问者无法枚举某个加入码是否存在、房主是谁或当前正在播放什么曲目。
- **即时深链唤起：** 通过 `<meta http-equiv="refresh" content="0;url=kikite://session/<CODE>?server=<url>">` 自动拉起原生 Kikite 应用。
- **操作按钮与兜底卡片：**
  - **Open in Kikite**（`kikite://session/<CODE>?server=<url>`）
  - **Open in Web App**（`/session/<CODE>?web=1`，当内置 Kikite Web UI 或 `ONZOKU_WEB_DIR` 可用时展示）
  - **手动信息卡片**，展示加入码与服务器 URL
  - **Download Kikite** 引导链接，指向 [Kikite Releases](https://github.com/Pulsar-DT/kikite/releases/latest)
- **严格的安全与隐私响应头：**
  - `Referrer-Policy: no-referrer`
  - `Cache-Control: no-store`
  - `X-Robots-Tag: noindex, nofollow`
  - `X-Frame-Options: SAMEORIGIN`
  - 严格的 `Content-Security-Policy`

---

## 跨服务器联邦一起听

联邦功能默认关闭（**按需开启**），可通过以下任一方式启用：
- 环境变量：`ONZOKU_FEDERATION=true`
- 或在 **Kikite → Settings → Server admin → Settings** 中实时开启 `federationEnabled`

可选联邦调优参数：
- `ONZOKU_FEDERATION_CACHE_MB`（默认 `500` MB）：联邦音频与封面图磁盘缓存上限。
- `ONZOKU_FEDERATION_ALLOW_PRIVATE`（默认 `false`）：仅在所有联邦节点位于受信任私有/局域网环境（RFC 1918 / 回环地址）时设为 `true`。
- `ONZOKU_PUBLIC_URL`（或实时 `publicUrl`）：确保对等服务器和客户端获得正确的公网可达 HTTPS 地址（在线修改后会实时同步传播）。

### 联邦对等节点曲目路由（`/rest/onzoku/sessions/peer/*`）

当来自不同 Onzoku 服务器的用户一起听歌时，客座成员也可以将**自己所在服务器**的曲目加入队列，而不会在他人端显示为 `"Unknown Track"`。Onzoku 通过专用的对等节点曲目接口实现跨服解析：

- `/rest/onzoku/sessions/peer/track`
- `/rest/onzoku/sessions/peer/stream`
- `/rest/onzoku/sessions/peer/coverArt`
- `/rest/onzoku/sessions/peer/lyrics`

### 安全与路由保障

1. **会话令牌认证（`X-Onzoku-Session-Token`）：** 所有对等节点曲目请求必须携带对应活跃联邦会话的有效 `X-Onzoku-Session-Token` 请求头。
2. **按会话粒度白名单：** 每个会话均维护严格的对等服务器与已入队曲目 ID 白名单。请求未入队曲目或未授权节点将被直接拒绝。
3. **SSRF 防护：** 所有出站对等服务器 URL 均会拦截私有地址、回环地址、链路本地地址与云元数据 IP 段（除非管理员显式开启 `ONZOKU_FEDERATION_ALLOW_PRIVATE=true`）。
4. **零跳本地短路：** 若队列中的曲目归属当前本机服务器，Onzoku 直接从本地存储提供服务，避免多余的自身 HTTP 回环请求。
5. **房主中继代理：** 当联邦成员点播其归属服务器上的曲目时，房主服务器可向其他听众（含临时访客）中继代理曲目元数据、音频流、封面图与歌词，并在本地缓存联邦封面图。
6. **本地预取与联邦歌词：** 客户端可自动预取下一首联邦曲目，并跨节点无缝获取同步歌词。
