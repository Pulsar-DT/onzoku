[English](../README.md) | **简体中文**

# Onzoku 文档中心

欢迎查阅 **Onzoku** 中文文档。Onzoku 是一款使用 Go 编写的高性能自托管 **OpenSubsonic 1.16.1** 音乐服务器，作为 **[Kikite](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)** 的官方配套后端打造（开箱内置 Kikite Web SPA，当前版本 `v0.0.93`），同时全面兼容标准 Subsonic 与 OpenSubsonic 客户端。

---

## 文档导航

| 指南 | 内容简介 |
|---|---|
| **[快速入门](./getting-started.md)** | Docker Compose（PostgreSQL 与 SQLite，内置 `HEALTHCHECK`）、`linux-amd64` / `linux-arm64` 构建、安全首次启动管理员引导、内置 Kikite Web（智能缓存 + `.br`/`.gz` 预压缩）、TV 二维码配对与反向代理设置。 |
| **[配置与环境变量](./configuration-and-environment.md)** | CLI 参数与 `onzoku restore` 恢复命令、全部 `ONZOKU_*` 环境变量（管理员引导、日志轮转与 JSON 格式、代理认证、CORS、ReplayGain、Webhook、播客、`mpv` 点唱机）、三元组索引搜索、SQLite 迁移前快照与 WAL 维护、HLS 自适应流媒体。 |
| **[媒体库、权限与用户](./libraries-permissions-and-users.md)** | 多媒体库与目录级增量监听扫描、按用户/按媒体库权限与 `PermAdmin` 边界、Bearer / 签名 `HttpOnly` 会话 Cookie、最小权限作用域 API 密钥与最近使用遥测、TV 配对、协作播放列表（`viewer`/`editor`）与共享智能播放列表、M3U/CUE/M4B。 |
| **[一起听与联邦](./listen-along-and-federation.md)** | 共享会话、跨服务器联邦一起听、临时访客访问、对等节点曲目路由（`X-Onzoku-Session-Token`、白名单、SSRF 防护）、跨媒体库兜底、`GET /session/<CODE>` URI 跳转页、SSE 加固与 `SeekRevision` 重播/循环同步。 |
| **[Discord RPC 与集成](./discord-rpc-and-integrations.md)** | 服务端 Discord Gateway 在线状态与扫码登录、Join Listen-Along 按钮、**HMAC-SHA256 签名出站 Webhook**、**多目标 ListenBrainz 兼容播放记录同步**（Maloja、Koito、自托管 ListenBrainz）、全局艺人热门歌曲、Labs 相似度与播放记录导入导出，以及 MusicBrainz 补全。 |
| **[歌词、标签与 Beets](./lyrics-tagging-and-beets.md)** | 多源同步歌词与后台歌词预取、**Picard 级三层匹配 Beets/AcoustID + MusicBrainz 标签器**、直接标签编辑，以及 96 维 MIR 声学分析器（`autoAnalyze`、艺人质心、**声学描述电台**与**多种子质心声学混音**）。 |
| **[API 与 OpenSubsonic](./api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 兼容性、HLS、ReplayGain、按用户实时 SSE（`/rest/onzoku/events`）、智能播放列表（`mood`/`between`/`maxPerArtist`/冻结）、防冲突播放列表补丁、协作权限、播客自动下载/清理与 OPML 2.0、`/share/<id>` SSR OpenGraph/Twitter Cards、零数据库封面缓存与校验备份归档包。 |
| **[领域契约](./contracts.md)** | 权威子系统行为不变量：歌词解析、上传去重、SQLite/Postgres 双库一致性、权限作用域、会话与联邦、流媒体/HLS/ReplayGain、Webhook、章节、Picard 标签器及运维指标。 |
| **[故障排查与常见问题](./troubleshooting-and-faq.md)** | 反向代理 / `ONZOKU_TRUSTED_PROXIES`、SSE 代理加固、`X-Request-Id`/`traceparent` 与 JSON 日志轮转、`/healthz`/`/readyz`/`/metrics`、FFmpeg/HLS、Webhook SSRF、媒体库健康检查、校验 `.tar.gz` 备份包与 `onzoku restore` 恢复。 |

---

## 其他资源

- **GitHub Wiki：** [Pulsar-DT/onzoku Wiki](https://github.com/Pulsar-DT/onzoku/wiki)
- **官方配套客户端：** [Kikite（桌面、移动、TV、车载与 Web）](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)
- **生态扩展集成：** [Kikite Integrations（CLI、OBS、KDE Plasma 与桌面工具）](https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md)
- **一致性测试套件：** [`docs/conformance/`](../conformance/)
- **发布版本与更新日志：** [GitHub Releases](https://github.com/Pulsar-DT/onzoku/releases) · [`CHANGELOG.md`](../../CHANGELOG.md)
