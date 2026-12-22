[English](../README.md) | **简体中文**

# Onzoku 文档中心

欢迎查阅 **Onzoku** 中文文档。Onzoku 是一款使用 Go 编写的高性能自托管 **OpenSubsonic 1.16.1** 音乐服务器，作为 **[Kikite](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)** 的官方配套后端打造（开箱内置 Kikite Web SPA，当前版本 `v0.0.93`），同时全面兼容标准 Subsonic 与 OpenSubsonic 客户端。

---

## 文档导航

| 指南 | 内容简介 |
|---|---|
| **[快速入门](./getting-started.md)** | Docker Compose（PostgreSQL 与 SQLite）、源码编译、首次启动管理员配置、内置 Kikite Web 应用（`v0.0.93`）、TV 二维码配对与反向代理设置（`ONZOKU_TRUSTED_PROXIES`）。 |
| **[配置与环境变量](./configuration-and-environment.md)** | CLI 命令行参数、`ONZOKU_*` 环境变量完整参考（代理认证、CORS 白名单、ReplayGain 转码、Webhook、播客、`mpv` 点唱机）、`config.json`、实时运行时设置、SQLite/PostgreSQL 与 **HLS 自适应流媒体**。 |
| **[媒体库、权限与用户](./libraries-permissions-and-users.md)** | 多媒体库架构、按用户/按媒体库权限与 `PermAdmin` 的边界、TV 二维码设备配对、反向代理请求头认证、个人 API 密钥、M3U 自动同步、`.cue`/`.m4b` 章节、按用户共享播放列表与自定义封面/头像。 |
| **[一起听与联邦](./listen-along-and-federation.md)** | 共享会话、跨服务器联邦一起听、临时访客访问、对等节点曲目路由（`X-Onzoku-Session-Token`、白名单、SSRF 防护）、跨媒体库兜底、`GET /session/<CODE>` URI 跳转页、SSE 加固与 `SeekRevision` 重播/循环同步。 |
| **[Discord RPC 与集成](./discord-rpc-and-integrations.md)** | 服务端 Discord Gateway 在线状态与扫码登录、Join Listen-Along 按钮、**HMAC-SHA256 签名出站 Webhook**、**ListenBrainz** 播放记录同步、全局艺人热门歌曲、Labs 相似度与播放记录导入导出，以及 MusicBrainz 元数据补全。 |
| **[歌词、标签与 Beets](./lyrics-tagging-and-beets.md)** | 多源同步歌词与后台歌词预取、**Picard 风格 AcoustID + MusicBrainz 标签器**（专辑聚类、交互式候选匹配、单曲前后对比、搜索/重新识别、手动附加 MBID/URL、手动标签覆盖、媒体库入队）、直接标签编辑，以及 96 维 MIR 声学分析器（`autoAnalyze`、艺人质心、`CorpusCache`）。 |
| **[API 与 OpenSubsonic](./api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 兼容性（`sonicSimilarity`、ListenBrainz `getTopSongs`）、HLS 流媒体、ReplayGain、章节、Webhook、TV 二维码配对、媒体库健康检查、SQLite 热备份、`/healthz`、`/readyz`、`/metrics` 与 `/rest/onzoku/*` 扩展接口。 |
| **[领域契约](./contracts.md)** | 权威子系统行为不变量：歌词解析、上传去重、SQLite/Postgres 双库一致性（`028_wave2b_ecosystem.sql`）、权限作用域、会话与联邦、流媒体/HLS/ReplayGain、Webhook、章节、Picard 标签器及运维指标。 |
| **[故障排查与常见问题](./troubleshooting-and-faq.md)** | 反向代理 / `ONZOKU_TRUSTED_PROXIES`、SSE 代理加固、`/healthz`/`/readyz`/`/metrics`、FFmpeg/HLS 缓存清理、Webhook SSRF、媒体库健康检查、权限排查、联邦连接与 SQLite 热备份。 |

---

## 其他资源

- **GitHub Wiki：** [Pulsar-DT/onzoku Wiki](https://github.com/Pulsar-DT/onzoku/wiki)
- **官方配套客户端：** [Kikite（桌面、移动、TV、车载与 Web）](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)
- **生态扩展集成：** [Kikite Integrations（CLI、OBS、KDE Plasma 与桌面工具）](https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md)
- **一致性测试套件：** [`docs/conformance/`](../conformance/)
- **发布版本与更新日志：** [GitHub Releases](https://github.com/Pulsar-DT/onzoku/releases) · [`CHANGELOG.md`](../../CHANGELOG.md)
