<p align="center">
  <a href="README.md">English</a> | <strong>简体中文</strong>
</p>

<div align="center">
  <img src="icon/onzoku-icon.svg" alt="Onzoku" width="84" height="84" />
  <h1>Onzoku</h1>
  <p><strong>使用 Go 编写的高性能自托管 OpenSubsonic 1.16.1 音乐服务器 —— <a href="https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md">Kikite</a> 的官方后端（开箱内置 Kikite Web）。</strong></p>

  <p>
    <a href="https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md"><img src="https://img.shields.io/badge/Companion%20Client-Kikite-0f766e?style=flat-square&logo=flutter&logoColor=white" alt="配套客户端: Kikite" /></a>
    <a href="https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md"><img src="https://img.shields.io/badge/Ecosystem-Kikite%20Integrations-0f766e?style=flat-square" alt="Kikite Integrations" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/releases"><img src="https://img.shields.io/github/v/release/Pulsar-DT/onzoku?include_prereleases&style=flat-square&color=0f766e" alt="Release" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/Pulsar-DT/onzoku/ci.yml?style=flat-square&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/Go-1.26-007d9c?style=flat-square&logo=go&logoColor=white" alt="Go 1.26" />
    <img src="https://img.shields.io/badge/docker-amd64%20%7C%20arm64-1d63ed?style=flat-square&logo=docker&logoColor=white" alt="Docker 多架构" />
    <img src="https://img.shields.io/badge/OpenSubsonic-1.16.1-0f766e?style=flat-square" alt="OpenSubsonic" />
    <a href="LICENSE"><img src="https://img.shields.io/github/license/Pulsar-DT/onzoku?style=flat-square&color=334155" alt="License" /></a>
  </p>

  <p>
    <a href="#快速开始"><strong>快速开始</strong></a> •
    <a href="#核心特性">核心特性</a> •
    <a href="https://github.com/Pulsar-DT/onzoku/wiki"><strong>Wiki</strong></a> •
    <a href="docs/zh-CN/README.md">中文文档</a> •
    <a href="#开发与测试">开发与测试</a> •
    <a href="https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md">Kikite 客户端</a> •
    <a href="https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md">生态集成</a>
  </p>
</div>

> **内置 Web 界面：** 多架构 Docker 镜像（`linux/amd64`、`linux/arm64`）与发布版二进制文件均开箱内置 **[Kikite](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)** Web SPA（`v0.0.93`，在 Kikite 发布新版本时通过 `kikite-web-updated` 自动同步）、服务器管理后台（Server Admin UI）、`ffmpeg`/`ffprobe`、`mpv`、`python3`、`chromaprint` 以及预构建的 **Beets** 虚拟环境。

---

## 快速开始

### Docker Compose — PostgreSQL（推荐）

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
# 修改 POSTGRES_PASSWORD、ONZOKU_DB_DSN 以及你的 /music 挂载路径
docker compose up -d
```

### Docker Compose — SQLite（单容器部署）

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
# 修改你的 /music 挂载路径
docker compose up -d
```

启动完成后：
- **Kikite Web 播放器与服务器管理后台：** `http://localhost:4100/`（首次启动时可通过 `ONZOKU_ADMIN_USER` / `ONZOKU_ADMIN_PASSWORD` 指定管理员凭据；若未设置密码，服务器会自动生成一次性随机强密码并输出至启动日志 —— 请登录后在 **Settings → Server admin → Users** 中管理账号）
- **OpenSubsonic API：** `http://localhost:4100/rest/`
- **预编译静态 Linux 二进制文件：** [`onzoku-linux-amd64`](https://github.com/Pulsar-DT/onzoku/releases/latest/download/onzoku-linux-amd64) · [`onzoku-linux-arm64`](https://github.com/Pulsar-DT/onzoku/releases/latest/download/onzoku-linux-arm64) · [所有发布版本](https://github.com/Pulsar-DT/onzoku/releases)

> **挂载卷说明：** 容器默认以非 root 用户 `onzoku`（`1000:1000`）运行。若使用宿主机目录绑定挂载 `/data`，请执行 `mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data`（或在 Compose 中设置 `user: "${UID}:${GID}"`）。反向代理与 TLS 配置请参阅 **[快速入门指南](docs/zh-CN/getting-started.md)**。

<details>
  <summary><strong>从源码构建（Go 1.26+ 与 FFmpeg）</strong></summary>

```bash
git clone https://github.com/Pulsar-DT/onzoku.git
cd onzoku
make build
./dist/onzoku --data ./data

# 可选：嵌入预构建的 Kikite Web 资源包
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 embed_web" -o onzoku ./cmd/main
```

</details>

---

## 核心特性

- **OpenSubsonic 1.16.1 + 自适应流媒体、智能播放列表与播客** —— 兼容 [Kikite](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)、Symfonium、Feishin、Tempo 与 Amperfy，提供 **HLS 自适应流媒体**（`/rest/hls.m3u8`）、带削波保护的**服务端 ReplayGain 转码**、**M3U/M3U8 自动同步**、**`.cue` 分轨表与 `.m4b` 有声书章节**、支持嵌套规则组 / `mood` / `between` / `maxPerArtist` / 实时预览 / **冻结为静态播放列表**的智能播放列表、**协作播放列表**（`viewer` / `editor` 角色）与共享智能播放列表、**防冲突 ID 级播放列表补丁**（`POST /rest/onzoku/playlists/patch`）、**播客自动下载 / 保留期清理与 OPML 2.0 导入导出**、`/share/<id>` 服务端渲染 **OpenGraph / Twitter Cards**、**ListenBrainz/MusicBrainz 艺人热门歌曲**（最高 5,000 首），以及 96 维 MIR **声学相似度（Sonic Similarity）**、**声学描述电台（Acoustic Descriptor Radio）**与**多种子质心声学混音（Multi-Seed Sonic Mix）**（融合近期播放与低评分反馈）。([API 指南 →](docs/zh-CN/api-and-opensubsonic.md))
- **实时同步、共享一起听与联邦** —— 提供按用户隔离的 **SSE 实时事件流**（`/rest/onzoku/events`，覆盖收藏、评分、播放列表、队列、偏好与扫描完成通知，支持 `Last-Event-ID` 断点续传）；以及基于代理加固 SSE 流（`no-transform` / `identity`）的实时多设备及跨服务器同步听歌会话，支持临时访客访问（`/rest/onzoku/sessions/guest/*`）、隐私保护的 `GET /session/<CODE>` URI 跳转页、联邦对等节点曲目路由（`/rest/onzoku/sessions/peer/*`）与单调 `SeekRevision` 同步。([一起听与联邦指南 →](docs/zh-CN/listen-along-and-federation.md))
- **Discord Gateway 在线状态、Webhook 与多目标 ListenBrainz 同步** —— 按用户独立运行的服务端 Discord Rich Presence（支持 Token 或扫码登录，AES-GCM 加密），支持多艺人格式化、**Join Listen-Along** 按钮及联邦 `publicCover.view` 封面缩略图；**HMAC-SHA256 签名出站 Webhook**；**多目标 ListenBrainz 兼容播放记录同步**（支持官方 ListenBrainz、Maloja、Koito 及自托管实例）、历史镜像、热门曲目、Labs 相似度及播放记录导入导出；并在 **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md)** 中提供桌面、OBS 与 CLI 工具。([Discord RPC 与集成指南 →](docs/zh-CN/discord-rpc-and-integrations.md))
- **安全认证、按用户/按媒体库隔离与 TV 二维码配对** —— 安全首次启动管理员引导（`ONZOKU_ADMIN_USER` / `ONZOKU_ADMIN_PASSWORD` 或一次性随机密码）、`Authorization: Bearer` 与签名 `HttpOnly` 会话 Cookie、**最小权限作用域 API 密钥与最近使用时间遥测**、**TV / 设备二维码配对**（`/pair/<CODE>`）、反向代理请求头认证（`Remote-User`）、多媒体库权限隔离、协作播放列表、自定义封面与头像、同步偏好设置，以及与 `PermAdmin` 清晰分离的媒体库级整理权限。([媒体库、权限与用户指南 →](docs/zh-CN/libraries-permissions-and-users.md))
- **多源歌词、Picard 级三层标签器与声学分析器** —— 支持内嵌标签、`.lrc`/`.ttml` 同名附属文件、LRCLib、lrc.red 与网易云音乐（NetEase），支持 `.lrc` 自动保存与**后台歌词预取**；全面升级的 **Picard 级三层匹配 Beets/AcoustID + MusicBrainz 标签器**（标识符精确匹配、时长/发行质量打分与合辑/艺人矛盾判别器），具备专辑聚类、交互式候选匹配、单曲差异对比、MusicBrainz 搜索/重新识别、手动附加 MBID/URL、手动标签覆盖与媒体库入队；支持直接编辑现有曲目标签；内置支持 `autoAnalyze`、声学电台与多种子混音的多工作线程**声学分析器（Sonic Analyzer）**。([歌词、标签与 Beets 指南 →](docs/zh-CN/lyrics-tagging-and-beets.md))
- **面向大型媒体库、可观测性与可靠运维设计** —— 支持 PostgreSQL（`pg_trgm` + `simple`/`unaccent` 索引化三元组检索）或 SQLite（WAL 读写连接池分离 + FTS5 `trigram` 检索 + 256 MiB mmap + 迁移前自动 `VACUUM INTO` 安全快照与 WAL 维护）、**可校验 `.tar.gz` 备份归档包与 `onzoku restore` CLI**、**目录级增量监听扫描与脏专辑终结**、**零数据库封面缓存 + ETag/304**、Web 客户端智能缓存与 `.br`/`.gz` 预压缩附属文件、`X-Request-Id`/`traceparent` 链路追踪与 Panic 恢复、按体积轮转日志与 JSON 日志格式（`ONZOKU_LOG_FORMAT=json`）、`linux-arm64` 构建与 Docker 内置 `HEALTHCHECK`、**媒体库健康检查**、`/healthz` + `/readyz` + Prometheus `/metrics`、`ONZOKU_TRUSTED_PROXIES` 与 CORS 白名单、EBU R128 ReplayGain、自定义 FFmpeg 转码配置（`-frag_duration 1000000`）以及 `mpv` 点唱机（Jukebox）。([配置与环境变量指南 →](docs/zh-CN/configuration-and-environment.md))

---

## 文档与 Wiki

完整指南收录于 **[Onzoku GitHub Wiki](https://github.com/Pulsar-DT/onzoku/wiki)** 与仓库内 [`docs/zh-CN/`](docs/zh-CN/README.md) 目录：

| 文档 | 涵盖主题 |
|---|---|
| **[快速入门](docs/zh-CN/getting-started.md)** | Docker Compose（PostgreSQL 与 SQLite）、源码构建、内置 Kikite Web（`v0.0.93`）、TV 二维码配对与反向代理配置 |
| **[配置与环境变量](docs/zh-CN/configuration-and-environment.md)** | CLI 参数、全部 `ONZOKU_*` 环境变量、反向代理认证、CORS、HLS 自适应流媒体、ReplayGain 转码与 `mpv` 点唱机 |
| **[媒体库、权限与用户](docs/zh-CN/libraries-permissions-and-users.md)** | 多媒体库架构、M3U/CUE/M4B 扫描、TV 配对、共享播放列表、自定义封面与 `PermAdmin` 权限矩阵 |
| **[一起听与联邦](docs/zh-CN/listen-along-and-federation.md)** | 共享会话、临时访客、节点曲目路由、`/session/<CODE>`、SSE 代理加固与 `SeekRevision` 同步 |
| **[Discord RPC 与集成](docs/zh-CN/discord-rpc-and-integrations.md)** | Discord Gateway 在线状态与扫码登录、签名出站 Webhook、ListenBrainz 热门歌曲/导入导出与 MusicBrainz |
| **[歌词、标签与 Beets](docs/zh-CN/lyrics-tagging-and-beets.md)** | 同步歌词与后台预取、Picard 风格 AcoustID + MusicBrainz 标签器、直接标签编辑与声学分析器 |
| **[API 与 OpenSubsonic](docs/zh-CN/api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 兼容性、HLS、Webhook、章节、`/rest/onzoku/*` 扩展与 [领域契约](docs/zh-CN/contracts.md) |
| **[故障排查与常见问题](docs/zh-CN/troubleshooting-and-faq.md)** | 反向代理 / SSE、FFmpeg/HLS 诊断、Webhook、媒体库健康检查、SQLite 热备份与权限问题 |

---

## 开发与测试

```bash
make test       # 单元测试（SQLite FTS5）
make test-full  # 带竞态检测的完整测试套件（设置 ONZOKU_PARITY_PG_DSN 可运行 Postgres 一致性测试）
make lint       # 使用 sqlite_fts5 构建标签运行 golangci-lint
```

- 生态系统：**[Kikite 客户端](https://github.com/Pulsar-DT/kikite/blob/main/README.zh-CN.md)** · **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations/blob/main/README.zh-CN.md)** · 贡献指南：[`AGENTS.md`](AGENTS.md) · 领域契约：[`docs/zh-CN/contracts.md`](docs/zh-CN/contracts.md) · 一致性测试套件：[`docs/conformance/`](docs/conformance/) · 更新日志：[`CHANGELOG.md`](CHANGELOG.md) · 许可证：[`LICENSE`](LICENSE)
