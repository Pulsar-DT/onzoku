[English](../lyrics-tagging-and-beets.md) | **简体中文**

# 歌词、标签、Beets 与声学分析

Onzoku 集成了多源同步歌词（含后台预取）、直接媒体库标签编辑、基于 **Beets + Chromaprint** 的 **Picard 风格 AcoustID + MusicBrainz 标签器**，以及支持单曲与艺人质心声学相似度的多工作线程**声学分析器（Sonic Analyzer）**。

---

## 多源同步歌词

Onzoku 实现了 OpenSubsonic `songLyrics`（`v1` 与 `v2`），并额外提供歌词解析追踪与在线编辑接口（`/rest/onzoku/lyricsTrace`、`/rest/onzoku/lyrics/{raw,save,refetch}`）。

### 支持的歌词来源

1. **本地同名附属文件（Sidecar）**：位于音频文件同目录的 `.lrc`、`.lyricsfile.yaml`、`.ttml`。
2. **音频内嵌标签**：内嵌的同步歌词与纯文本歌词。
3. **LRCLib**（可通过 `ONZOKU_LRCLIB_BASE` 指定自定义镜像）。
4. **lrc.red**（可通过 `ONZOKU_LRARED_BASE` 配置；采用 ISRC 优先查询与 `±2s` 时长校验，支持按用户独立开关 `lrared_allow_by_model` AI 生成歌词）。
5. **网易云音乐（NetEase Cloud Music）**（可通过 `ONZOKU_NETEASE_BASE` 配置；支持逐字同步 `yrc` 与逐行同步 `lrc`，自动剔除元数据与制作人员冗余行）。

### 按用户优先级排序

歌词源优先级**按认证用户独立存储**，通过 `/rest/getLyricProviders` 与 `/rest/setLyricProviders` 管理。默认分级遍历顺序优先命中逐字同步歌词，其次逐行同步与纯文本兜底：

```text
lrclib:word → lrc.red:word → netease:word → embedded:line → lrclib:line → lrc.red:line → netease:line → embedded:plain → lrclib:plain
```

### `.lrc` 附属文件持久化与来源保留

- 本地附属文件会直接返回而无需外部网络请求（除非通过 `skipStored` 或 trace 显式跳过）。
- 当客户端请求 `enhanced=true` 且本地附属文件仅包含逐行或纯文本歌词时，Onzoku 会继续尝试逐字同步提供方，同时保留本地附属文件作为保底回退。
- 当外部提供方命中歌词时，Onzoku 会将其保存为曲目同目录的附属文件，并在缓存的 `.lrc` 附属文件中**完整保留外部来源标识（provenance）**。
- Onzoku 同时在 `<data>/lyrics/<sha256>.txt` 维护磁盘缓存（命中 TTL `30d`，未命中 TTL `6h`），并在发现更高优先级的逐字同步歌词时执行缓存升级。
- TTML 中的多演唱者 `<ttm:agent>` 与和声 `<span ttm:role="x-bg">` 标签会被准确映射为 `StructuredLyrics.Agents` 与 `CueLine`（含 `agentId` 及 `role: "bg"`）。

完整行为不变量请参阅 [领域契约 —— 歌词解析](./contracts.md#1-歌词解析与提供方规则)。

### 后台歌词预取（`PermAdmin`）

管理员可启动限速的后台任务，为媒体库中尚缺少歌词的曲目批量获取并缓存歌词：

- `POST /rest/onzokuLyricsPrefetch`（或 `/api/admin/lyricsPrefetch`）—— 启动后台预取任务（`delayMs` 默认 `500` ms，上限 `10000` ms；`concurrency` 默认 `1`，上限 `4`；可选 `limit`）。
- `GET /rest/onzokuLyricsPrefetchStatus`（或 `GET /rest/onzokuLyricsPrefetch` / `GET /api/admin/lyricsPrefetch`）—— 查看任务运行状态与进度计数。
- `DELETE /rest/onzokuLyricsPrefetch`（或 `POST` 携带 `action=cancel` / `DELETE /api/admin/lyricsPrefetch`）—— 取消正在运行的预取任务。

---

## 文件上传与 Picard 风格 AcoustID + MusicBrainz 标签器

### 统一上传接口（`/rest/upload.view`）

拥有 `PermUpload` 权限的用户可上传单文件、多文件批次、完整文件夹目录树（保留相对路径及 `.jpg`/`.png`/`.webp`/`.lrc`/`.txt` 同名附属文件）以及压缩包（`.zip`、`.tar`、`.tar.gz`/`.tgz`、`.tar.bz2`/`.tbz2`）。

- 重复上传已有曲目时，按「精确路径 → ISRC → MusicBrainz Recording/Track ID → `(目录, 碟号, 曲目号)`」的严格顺序去重，确保曲目 ID、播放统计与播放列表引用保持不变。
- 开启自动标签器时，上传的音频会先进入暂存区，按批次（`30m` TTL）聚类为专辑/发行组与零散单曲供可视化审核，再整理迁入媒体库。

### Picard 风格 AcoustID + MusicBrainz 标签器

官方 Docker 镜像预装了 `python3`、`chromaprint`（`fpcalc`）以及位于 `/opt/tagger-venv` 的预构建 **Beets + AcoustID 虚拟环境**（通过 `ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python` 自动生效）。在裸机部署中，管理员可在 **Kikite → Settings → Server admin → Tagger**（`/rest/onzoku/tagger/install`）一键安装或管理虚拟环境。

#### 核心能力

- **Picard 风格专辑聚类（`internal/tagger/cluster.go`）：** 结合内嵌标签（`MBReleaseID`、专辑/专辑艺人/合辑标志）与目录/文件名启发式规则（曲目编号前缀、中日韩斜杠、连字符拆分与噪声后缀清理），自动将上传或媒体库入队的曲目分组为专辑集群与零散单曲。
- **Picard 级三层匹配引擎（Beets + AcoustID + MusicBrainz）：** 使用 `chromaprint`（`fpcalc`）提取音频指纹并查询 AcoustID（`useAcoustID`，内置或自定义 `acoustIDKey`，最低置信度阈值 `0.50`），结合限速 MusicBrainz WS/2（`1.05s` 节流）与全新重构的三层评分引擎计算精准的 0–100 置信度：
  1. **第一层（精确标识符匹配）：** 优先核验 ISRC、条形码（Barcode）、目录号（Catalog Number）与 MusicBrainz Release/Recording/Artist ID，命中精确标识给予强加分，不匹配时施加置信度上限。
  2. **第二层（时长与发行质量评估）：** 引入 Picard 级大幅时长偏差判别器（60 秒至 600 秒渐进衰减）与发行质量评分，对非精确匹配的 Bootleg / 伪发行版本（Pseudo-Release）自动降权。
  3. **第三层（合辑约束与矛盾判别器）：** 严格区分普通专辑与合辑（Various Artists），并针对艺人矛盾与专辑标题矛盾施加判别惩罚，杜绝错误张冠李戴。
- **交互式候选匹配与单曲前后差异对比：** 每个候选结果均包含 `dataSource`、`album`、`artist`、`year`、`country`、`media`、`label`、`trackCount`、`confidence`、`distance`、`coverUrl` 以及**逐曲目前后对比（diff）**（`sourcePath`、`before`、`after`、`destPath`、`distance`）。
- **交互式搜索、重新识别与拆分为单曲：**
  - `POST /rest/onzoku/tagger/reidentify`（同时支持 `/api/tagger/reidentify`）—— 对队列项重新执行识别，或传入 `splitSingles: true` 将专辑集群拆分为独立的单曲队列项。
  - `POST /rest/onzoku/tagger/search`（同时支持 `/api/tagger/search`）—— 按 `artist`、`album`、`title` 或 `query` 搜索 MusicBrainz，或直接解析 `releaseId` / `recordingId`（支持粘贴完整 MusicBrainz 发行/录音链接）。
  - `POST /rest/onzoku/tagger/attach`（同时支持 `/api/tagger/attach`）—— 将选中的搜索候选或直接输入的 MusicBrainz Release/Recording ID 或 URL 附加到队列项并选中以待审核应用。
- **应用时支持手动标签覆盖：** `POST /rest/onzoku/tagger/apply` 接受逐曲目的 `overrides[]`（`title`、`artist`/`artists`、`album`、`albumArtist`/`albumArtists`、`genre`、`year`、`track`/`trackTotal`、`disc`/`discTotal`、`mbRecordingId`、`mbReleaseId`），覆盖合并到所选候选结果之上，同时支持 `organizeFiles`、`fetchArt` 与 `pathTemplate` 选项。
- **现有媒体库安全入队（`/rest/onzoku/tagger/enqueue-library`）：** 可将任意有权限访问的媒体库中的现有曲目（`songIds`）、专辑（`albumId`）或艺人（`artistId`）安全送入交互式标签器队列，且不丢失媒体库归属。辅助脚本与路径模板中的多艺人值统一以 `"; "` 分隔。

#### 权限划分

- **仅管理员配置（`PermAdmin`）：** `/rest/onzoku/tagger/{install,uninstall,config,previewPath}`。
- **按媒体库用户工作流（`PermNone`）：** `/rest/onzoku/tagger/{status,queue,identify,reidentify,search,attach,apply,skip,delete,enqueue-library}`，严格限定在调用者有权限的媒体库内。

---

## 直接编辑现有媒体库标签

如果只需快速修正元数据而无需运行完整的 Beets 导入流程，任意对目标媒体库拥有访问权限的认证用户均可原地直接修改音频内嵌标签：

| 接口 | 作用范围 | 可编辑字段 |
|---|---|---|
| `/rest/onzoku/tags/song` | 单首曲目 | `title`、`artist`、`artists`、`album`、`albumArtist`、`albumArtists`、`genre`、`year`、`track`、`trackTotal`、`disc`、`discTotal`、`comment`、`label` |
| `/rest/onzoku/tags/album` | 整张专辑全部曲目 | `album`、`albumArtist`、`artist`、`genre`、`year`、`label`、`discTotal` |
| `/rest/onzoku/tags/artist` | 艺人级批量更新 | 更新可访问媒体库内该艺人的相关元数据 |

修改会通过 `taglib` 直接写回底层音频文件，并自动刷新数据库索引。在 Docker 中使用时，请确保 `/music` 以读写模式挂载。

---

## 多工作线程声学分析器（Sonic Analyzer）

Onzoku 内置的**声学分析器**（`internal/sonic`）可提取 **96 维分块归一化 MIR 声学向量**（涵盖 5 大听感特征族：**音色（Timbre）**、**频谱纹理与对比度（Spectral Texture & Contrast）**、**调性无关和声与音调（Key-Invariant Harmony & Tonality）**、**节奏/速度/律动（Rhythm/Tempo/Groove）**、**动态与能量包络（Dynamics & Energy Envelope）**），同时估算情绪（mood）、能量（energy）、明亮度（brightness）与 BPM，并以 `media_file_id` 为主键持久化至 SQLite 或 PostgreSQL（文件移动后仍自动保留）。

相似度检索与平滑过渡路径计算基于**内存 `CorpusCache`**（每次分析完成后自动失效重建），并应用以下算法优化：
- **语料库级 Z-score 标准化：** 在用户可访问的媒体库语料上动态标准化（当已分析曲目 `>= 8` 首时激活）。
- **CSLS（Cross-Domain Similarity Local Scaling）去中心化降枢纽：** 消除高维空间中的“枢纽（hub）”曲目垄断推荐结果的现象。
- **MMR（Maximal Marginal Relevance）多样性重排：** 在听感相关性与曲目/艺人多样性之间取得平衡。
- **艺人级声学质心：** `CorpusCache` 自动聚合每位艺人的声学向量质心，即便缺少外部风格标签，也能直接在声学空间中完成相似艺人查找与按艺人起播的电台推荐。

### 安装配置与权限

- **管理员安装与调优（`PermAdmin`）：** 通过 `/rest/onzoku/sonic/{install,uninstall,config,stop}` 安装/卸载 Python 虚拟环境（`numpy` + `scipy`，借助 `ffmpeg` 解码）、切换 `enabled` 与 **`autoAnalyze`**（扫描后自动触发声学分析）、配置 `workers` 线程数或中止正在运行的任务。
- **按媒体库分析（任意已认证用户）：** 通过 `/rest/onzoku/sonic/{status,analyze}` 查看分析进度或对有权限的媒体库触发分析（支持 `libraryId` 与可选 `force`）。

### 驱动的 API 接口

只要启用了 Sonic 或至少有一首曲目已完成分析（`analyzed > 0`），Onzoku 便会在 `getOpenSubsonicExtensions.view` 中声明 **`sonicSimilarity`（v1）** 扩展，并驱动以下接口：

- `/rest/getSonicSimilarTracks.view` —— 查找围绕锚点曲目听感最相似的歌曲（`id`，`count` 默认 `10`，最大 `500`）。
- `/rest/findSonicPath.view` —— 在两首曲目之间生成听感平滑过渡的播放列表（`startSongId`、`endSongId`，`count` 默认 `25`，最大 `100`）。
- `/rest/onzoku/sonic/radio` —— **声学描述电台（Acoustic Descriptor Radio）**：支持选择内置氛围预设（`preset`）或按能量、明亮度、节奏/BPM、情绪等连续声学描述符动态筛选并排序生成个性电台。
- `/rest/onzoku/sonic/mix` —— **多种子质心声学混音（Multi-Seed Centroid Sonic Mix）**：基于一首或多首种子曲目（`seedTrackIds`）或整张播放列表（`playlistId`）计算声学空间质心，支持排除曲目与负向参考曲目（`negativeTrackIds`、`negativeWeight`），并自动融合用户的**近期播放记录**与**低评分反馈**，减少重复推送与不喜欢曲风的权重。
- `/rest/getSimilarSongs.view` / `getSimilarSongs2.view` —— 按曲目查询时优先采用 `CorpusCache` 声学近邻并结合 ListenBrainz Labs `similar-recordings` 佐证（最后回退至元数据/流派）；按艺人 ID 查询时混合该艺人自身作品与经 MMR 多样化后的艺人质心声学近邻。
- `/rest/getArtistInfo.view` / `getArtistInfo2.view` —— 优先使用艺人声学质心填充 `similarArtist`，其次回退至已存储的 MusicBrainz/元数据相似艺人。
- `/rest/onzoku/getQuickPicks` —— 为首页提供结合声学特征的个性精选（Quick Picks）。
