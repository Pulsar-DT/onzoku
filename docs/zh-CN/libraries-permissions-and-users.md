[English](../libraries-permissions-and-users.md) | **简体中文**

# 媒体库、权限与用户

Onzoku 专为多用户家庭与共享服务器设计，在**按用户（per-user）**功能、**按媒体库（per-library）**功能与**服务器管理员（`PermAdmin`）**控制权之间划分了清晰的安全边界。

---

## 多媒体库架构

Onzoku 支持多个彼此独立的音乐媒体库（在 Subsonic 协议中映射为 `musicFolders`）：

- **启动初始化媒体库：** 启动时从 `ONZOKU_LIBRARIES`（逗号分隔路径）或 `config.json` 中的 `libraries` 自动导入。
- **管理员实时管理：** 管理员可在 **Settings → Server admin → Libraries**（`/rest/onzoku/library`）在线添加、重命名、查看或移除媒体库。
- **按用户访问控制：** 每个用户仅被授予特定媒体库 ID 的访问权限（`user_library_access`）。所有浏览、搜索、统计、播放列表、声学相似度、MusicBrainz 补全和打标操作均严格限定在调用者有权访问的媒体库范围内。
- **用户专属上传媒体库：** 用户可以拥有专属的个人上传媒体库（`library.user_id != ''`）。通过 `/rest/onzoku/uploadLibrary`（`status`、`share`、`unshare`），用户可随时切换该上传媒体库是仅自己可见还是向服务器内其他用户全局共享。个人上传库在 `updateUser` 时会被保留、在 `deleteUser` 时会被移除；若设置为全局共享，则新建用户也会自动继承其访问权限。

---

## 权限边界

### Subsonic 角色标志

每个用户账号都具备标准的 OpenSubsonic 角色标志，由路由中间件统一校验（`internal/subsonic/permissions.go`）：

| 权限常量 | 用户角色字段 | 适用范围 |
|---|---|---|
| `PermNone` | *(任意已认证用户)* | 浏览、搜索、歌词、章节、封面、头像、收藏、播放记录同步与导入导出、书签、播放队列、一起听会话、TV 配对审批、按用户共享播放列表访问、个人偏好设置，以及媒体库作用域内的整理工具。 |
| `PermAdmin` | `AdminRole` | 服务器全局设置、用户管理、邀请与密码重置链接、媒体库增删改查、转码配置编辑、出站 Webhook、媒体库健康检查、后台歌词预取、SQLite 热备份、日志查看、Python 虚拟环境安装、网络电台增删改查。 |
| `PermSettings` | `SettingsRole` | 通过 `changePassword.view` 修改密码。 |
| `PermStream` | `StreamRole` | 音频串流（`stream.view`、`getTranscodeDecision.view`、`getTranscodeStream.view`、`hls.m3u8`）。 |
| `PermDownload` | `DownloadRole` | 原始音频文件下载（`download.view`）。 |
| `PermUpload` | `UploadRole` | 上传音频文件、文件夹与压缩包（`upload.view`）。 |
| `PermPlaylist` | `PlaylistRole` | 普通播放列表与智能/动态播放列表（`/rest/onzoku/smartPlaylist`）。 |
| `PermShare` | `ShareRole` | 创建、更新与删除公开分享（`createShare.view` 等）。 |
| `PermPodcast` | `PodcastRole` | 添加、刷新、下载与删除播客频道及单集。 |
| `PermJukebox` | `JukeboxRole` | 控制基于 `mpv` 的服务端点唱机（`jukeboxControl.view`）。 |
| `PermComment` | `CommentRole` | 服务器聊天消息（`addChatMessage.view`、`getChatMessages.view`）。 |
| `PermCoverArt` | `CoverArtRole` | 封面图角色标志。 |
| `PermVideoConversion` | `VideoConversionRole` | 视频转码角色标志。 |

### 按用户 / 按媒体库权限 vs `PermAdmin`

Onzoku 刻意避免让个人工作流或媒体库级整理依赖 `PermAdmin`：

- **按用户隔离（任意已认证用户可用，仅限本人账号）：**
  - **个人 API 密钥与 TV 二维码配对：** 创建、查看、吊销和删除自己的 API 密钥（`/rest/onzoku/apiKey`），或审批 TV 配对码（`/rest/onzoku/devicePair/approve`）。管理员可查看或管理所有用户的密钥。
  - **云端同步偏好与自定义头像：** `GET/PUT /rest/onzoku/user/preferences` 及自定义头像上传/删除（`/rest/onzokuSetAvatar`、`/rest/onzokuDeleteAvatar`、`/api/avatar`；支持 JPEG/PNG/WebP，最大 5 MiB）。
  - **自助账号信息更新：** 修改用户名（`newUsername`）、密码或邮箱（`/rest/onzoku/user/account`）。
  - **Discord Gateway 在线状态与扫码登录：** `/rest/onzoku/user/discord-presence`、`/rest/onzoku/discordPresence/*`。
  - **歌词源优先级排序：** `/rest/getLyricProviders` 与 `/rest/setLyricProviders`（含 `lrc.red` AI 歌词开关）。
  - **多目标 ListenBrainz 兼容播放记录同步与迁移：** 绑定/解绑个人主 ListenBrainz Token 并触发历史同步（`/rest/onzoku/integrations/listenBrainz/*`），管理多个 ListenBrainz 兼容同步目标（如官方 ListenBrainz、Maloja、Koito 或自托管实例，`/rest/onzoku/integrations/scrobbleTargets`），以及以 JSON 或 CSV 格式导出/导入个人播放记录（`/rest/onzokuExportScrobbles`、`/rest/onzokuImportScrobbles`）。
  - **协作播放列表与共享智能播放列表：** 将私密播放列表或智能播放列表定向分享给指定用户，而无需将其设为全局公开（`/rest/onzokuPlaylistAccess`、`/api/playlists/access`，仅播放列表所有者或管理员可修改）。普通播放列表支持细粒度协作角色：**`viewer`**（只读浏览与播放）与 **`editor`**（可增删、重排曲目或使用防冲突补丁接口协作编辑）；智能播放列表支持以只读形式向指定用户共享。
- **按媒体库隔离（任意已认证用户可用，按其有权限的媒体库校验）：**
  - **媒体库扫描：** 通过 `/rest/onzoku/scan` 触发自己有权限的媒体库扫描（标准 `startScan.view` 仍限定为 `PermAdmin`）。
  - **Picard 风格 AcoustID + MusicBrainz 标签器：** `/rest/onzoku/tagger/{status,queue,identify,reidentify,search,attach,apply,skip,delete}` 与 `/rest/onzoku/tagger/enqueue-library`。
  - **直接编辑现有曲目标签与自定义封面：** `/rest/onzoku/tags/{song,album,artist}` 与 `/rest/onzokuSetCoverArt` / `/rest/onzokuDeleteCoverArt`（`/api/coverArt`；支持为专辑、艺人、播放列表上传 JPEG/PNG/WebP 封面，最大 10 MiB）。
  - **声学分析：** 查看进度并对有权限的媒体库触发分析（`/rest/onzoku/sonic/{status,analyze}`）。
  - **MusicBrainz 元数据补全：** 对有权限的媒体库触发艺人/专辑信息补全并获取实时进度（`/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`）。
- **仅服务器管理员（`PermAdmin`）：**
  - 服务器全局运行时配置（`/rest/onzoku/settings`、`/rest/onzoku/server`）、服务器日志（`/rest/onzoku/logs*`）、SQLite 热备份（`/rest/onzokuAdminBackup`）、媒体库健康检查（`/rest/onzokuLibraryHealth`）、后台歌词预取（`/rest/onzokuLyricsPrefetch*`）、出站 Webhook（`/rest/onzokuWebhooks`、`/rest/onzokuWebhookTest`）以及媒体库根目录增删改（`/rest/onzoku/library`）。
  - 用户创建、删除、角色分配及一次性**邀请 / 密码重置链接**（`/rest/onzoku/admin/users/invite`、`/rest/onzoku/admin/users/reset-link`）。
  - 转码配置增删改（所有用户均可读取配置；仅管理员可创建/更新/删除）以及转码缓存统计/清理。
  - 后端 Python 虚拟环境安装、卸载与全局配置，包括 Beets/AcoustID 标签器（`/rest/onzoku/tagger/{install,uninstall,config,previewPath}`）与声学分析器（`/rest/onzoku/sonic/{install,uninstall,config,stop}`）。

---

## 个人 API 密钥、作用域与身份认证

Onzoku 支持多种标准与现代扩展身份认证方式：

1. **加盐 MD5 Token（`u` + `t` + `s`）** —— 标准 Subsonic 1.13+ 认证方式。
2. **OpenSubsonic API 密钥（`apiKeyAuthentication` v1）** —— 可通过查询参数/表单（`apiKey=<key>`）或 **`Authorization: Bearer <apiKey>`** 请求头传递，避免密钥泄露到访问日志或浏览器历史记录中。
3. **签名 `HttpOnly` 会话 Cookie（浏览器 / Web SPA）** —— 通过 `POST /rest/onzoku/auth/login`（别名 `/api/auth/login`）凭账号密码登录，签发经 HMAC-SHA256 签名（由 `ONZOKU_MASTER_KEY` 派生密钥）的 `onzoku_session` `HttpOnly` Cookie（默认有效期 30 天，支持 `POST /rest/onzoku/auth/logout` 登出清除），使浏览器客户端无需在前端存储明文凭据或 API 密钥。
4. **明文 / 十六进制编码密码（`u` + `p`）** —— 兼容旧版客户端（请务必在 HTTPS 下使用）。
5. **反向代理请求头认证（SSO）** —— 当 `ONZOKU_PROXY_AUTH_ENABLED=true` 且请求来自 `ONZOKU_TRUSTED_PROXIES` 且不含 `Authorization` 请求头时，Onzoku 会直接认证 `ONZOKU_PROXY_AUTH_HEADER`（默认 `Remote-User`）指定的用户名，并可通过 `ONZOKU_PROXY_AUTH_AUTO_CREATE=true` 自动创建非管理员账号。

### 最小权限作用域 API 密钥与使用遥测

用户可在 Kikite 中或通过 `/rest/onzoku/apiKey?action=create|list|revoke|delete` 管理个人 API 密钥。密钥在入库前进行哈希处理，支持可选过期时间、**最近使用时间（`lastUsedAt`）遥测**，以及按需收窄的**最小权限作用域（`scopes`）**：

| 作用域 | 授权范围 |
|---|---|
| `*` | 继承该用户的全部权限（未指定 `scopes` 时的兼容默认值）。 |
| `browse`（别名 `read`） | 浏览媒体库、搜索、歌词、章节与元数据读取。 |
| `stream` | 音频串流、转码与 HLS 播放。 |
| `playlists`（别名 `playlist`） | 普通与智能播放列表读写、协作补丁与 M3U8 导入导出。 |
| `scrobble` | 播放进度上报、scrobble 与收藏/评分标注。 |
| `upload` | 上传音频文件与压缩包。 |
| `tagger` | 标签器队列与直接标签编辑。 |
| `admin` | 管理员接口（仍要求所属用户本身具备 `PermAdmin`）。 |

### TV / 设备二维码配对

针对不方便输入密码的电视与客厅设备，Kikite TV 通过 `/rest/onzoku/devicePair/start` 发起短期配对会话，并在屏幕上展示指向 `https://<server>/pair/<CODE>` 的二维码与 6 位配对码（`XXX-XXX`，有效期 `10m`）。任意已登录用户可在手机或网页浏览器中批准配对（`/rest/onzoku/devicePair/approve` 或 **Settings → Server & Account → Pair a TV / Device**），系统会为其签发一枚遵循最小权限原则的个人 API 密钥（默认作用域：`browse,stream,playlists,scrobble`）并一次性下发给等待中的设备。

### 用户邀请与密码重置链接

管理员可生成一次性注册邀请或账号恢复链接：
- **邀请链接：** `/rest/onzoku/admin/users/invite` → 提供 `/invite/<token>` 页面，由受邀用户自行设置用户名与密码。
- **重置链接：** `/rest/onzoku/admin/users/reset-link` → 允许现有用户自行重设新密码，无需由管理员代设明文密码。

---

## 媒体库扫描、多艺人格式化与元数据

### 扫描与实时目录监听

- **多工作线程批量扫描：** 可通过 `ONZOKU_SCAN_WORKERS` 与 `ONZOKU_SCAN_BATCH` 调节并发与批大小。
- **定时扫描：** 通过 `ONZOKU_SCAN_INTERVAL`（秒）或实时 `scanInterval`（如 `1h`、`6h`）开启。
- **实时目录级增量监听与脏专辑终结：** 开启 `ONZOKU_WATCH=true`（或实时 `watchEnabled`）即可使用跨平台 `fsnotify` 监听媒体库目录变更，并支持可配置的防抖窗口（`ONZOKU_WATCH_DEBOUNCE`，默认 `5s`）。监听扫描器仅针对发生变动的目录执行**目录级增量重扫**，并仅对受影响的**脏专辑（dirty albums）**重新汇总封面、时长、曲目数与元数据，大幅降低大型媒体库的磁盘 I/O 与扫描耗时。
- **EBU R128 ReplayGain：** 当 `ONZOKU_COMPUTE_REPLAYGAIN=true`（默认开启）时，对缺少 ReplayGain 标签的曲目自动调用 FFmpeg 计算响度。

### 多艺人 `"; "` 分隔格式化与冠词忽略排序

- **多艺人格式化：** Onzoku 完整保留曲目与专辑中的多个艺人信息。在标签器辅助脚本、路径模板及直接标签编辑中，多艺人值统一使用 **`"; "`** 分隔，确保多值标签客户端与单字符串显示客户端都能准确解析合作艺人。
- **忽略前导冠词：** `getIndexes.view` 与 `getArtists.view` 在排序与字母分组时会自动忽略前导 `"The "` 冠词（例如 `"The Beatles"` 会归入 `B` 组）。

### 自动 `.m3u` / `.m3u8` 媒体库播放列表同步

在媒体库扫描期间，Onzoku 会自动发现音乐目录内的 `.m3u` 与 `.m3u8` 文件并同步为数据库播放列表：

- 解析 `#PLAYLIST:` 标题、相对路径、Windows 反斜杠、URL 编码路径及 `file://` URI（自动跳过外部 `http(s)://` 链接）。
- 相对于播放列表所在目录或媒体库根目录执行大小写不敏感匹配，并写入确定性 ID 的同步播放列表（`id = "m3u-<hash>"`，按 `source_path` 追踪）。
- 个人专属上传库中的播放列表以私密形式归属该库所有者；共享媒体库中的播放列表以公开形式归属服务器管理员。
- 当磁盘上的 `.m3u`/`.m3u8` 文件被删除时，下次扫描会自动移除对应的同步播放列表。

### `.cue` 分轨表与 `.m4b` 有声书章节

Onzoku 在媒体库扫描时自动提取曲目与有声书章节并存入 `media_chapters` 表：

- **`.cue` 分轨表：** 解析 `TITLE`、`PERFORMER`、`REM DATE`、`REM GENRE`、`FILE`、`TRACK NN AUDIO` 与 `INDEX 01 MM:SS:FF`（1/75 秒 CD 帧），将章节（`source: "cue"`）附加到底层音频文件上，而不会产生重复的 `media_file` 记录。
- **`.m4b` 有声书：** 自动调用 `ffprobe -show_chapters` 探测 `.m4b` 文件（若系统中缺少 `ffprobe` 则优雅跳过）并持久化内嵌章节标记（`source: "embedded"`）。
- 客户端可通过 `GET /rest/onzokuGetChapters`（或 `/api/tracks/chapters`）携带 `?id=<trackId>`（或 `?trackId=...`）获取章节列表。

### 协作播放列表、共享智能播放列表与自定义封面/头像

- **协作播放列表（`viewer` / `editor` 角色）与共享智能播放列表：** 播放列表所有者（或管理员）可通过 `/rest/onzokuPlaylistAccess`（`/api/playlists/access`）为私密播放列表配置按用户访问权限，并可为每位协作者指定 **`viewer`**（只读）或 **`editor`**（可编辑曲目列表与提交防冲突补丁）角色；智能播放列表也支持向指定用户定向共享。
- **自定义封面与头像：** 有权限的用户可为专辑、艺人、播放列表上传或清除自定义 JPEG/PNG/WebP 封面（`/rest/onzokuSetCoverArt`、`/rest/onzokuDeleteCoverArt`、`/api/coverArt`；最大 10 MiB），也可上传或清除个人头像（`/rest/onzokuSetAvatar`、`/rest/onzokuDeleteAvatar`、`/api/avatar`；最大 5 MiB）。

### 绝对地址 `artistImageUrl` 解析

在所有艺人、搜索与收藏相关的 OpenSubsonic 接口中 —— 包括 `getArtists`、`getArtist`、`getArtistInfo`、`getArtistInfo2`（含 `similarArtist`）、`search`、`search2`、`search3` 以及 `getStarred`、`getStarred2` —— Onzoku 始终将 `artistImageUrl` 解析为**完整的绝对 `http(s)://...` URL**（保留已有外部图片链接，并将服务器本地封面基于 `PublicURL` 或受信任反向代理请求头拼接为完整地址）。
