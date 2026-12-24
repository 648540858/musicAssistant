# 音乐助手 MusicAssistant

自托管的本地音乐库管理工具，内嵌 Web 界面，面向飞牛（fnOS）iframe 网关部署。

**语言**：[简体中文]（本文件） · [English](README.en.md)

---

## 功能概述

本项目提供本地音乐库的完整管理能力，主要功能如下：

- 增量扫描建库，基于 SQLite 存储歌曲、艺术家与专辑信息
- 多源元数据刮削补全（QQ音乐、酷狗、网易云、酷我、LRCLIB、iTunes）
- 单曲元数据编辑、封面上传与回滚
- 歌词与封面嵌入
- 内置播放视图（同步滚动歌词、封面背景、预览缓存）
- 重复检测与模板整理
- 飞牛音乐账号集成（收藏与歌单管理）
- 所有写操作记录历史，支持撤销

## 界面截图

<!-- 截图占位：请在此处插入以下界面截图（建议存放于 docs/screenshots/ 目录） -->

<!-- 曲库界面：![曲库界面](docs/screenshots/library.png) -->

<!-- 编辑弹窗：![编辑弹窗](docs/screenshots/edit.png) -->

<!-- 播放视图：![播放视图](docs/screenshots/player.png) -->

<!-- 设置页面：![设置页面](docs/screenshots/settings.png) -->

## 功能说明

### 库、扫描与操作历史

- 歌曲、艺术家、专辑、字段来源与操作记录存储于 SQLite（`<data-dir>/library.db`，WAL 模式）；旧版 `index.json` 自动迁移。
- 增量扫描：未变文件（size 与 mtime 相同）直接跳过；新增或变更文件重新读取并批量提交；删除文件在全量遍历完成后移除；中断的扫描无需重读已提交文件即可续扫。
- 字段来源追踪：每个标签字段记录其来源（`local`、`qq`、`kugou`、`user`）。
- 操作历史：记录手动编辑、刮削、元数据写入与整理移动，均可在界面或 `POST /api/undo` 撤销。

### 元数据刮削补全

- 数据源：QQ音乐、酷狗、网易云、酷我（网页端接口）、LRCLIB（开源歌词库）、iTunes Search API；各源独立限流，并配有 10 分钟内存缓存。
- 候选对比：`GET /api/metadata/candidates?path=...` 返回各源最佳匹配，包含评分与置信度（high / medium / low）。
- 字段级预览与应用：选择候选，勾选字段（标题、歌手、专辑、年份、歌词、封面）；默认仅填充缺失字段，可选覆盖写入；标签原子写入并生成撤销快照。
- 支持格式：MP3、FLAC、DSF/DFF/APE（ID3 前缀）、WMA（ASF）、M4A、OGG、WAV（读取）、AIF/AIFF（读取）。
- 兼容旧接口：`/api/scrape`、`/api/scrapeBatch`、`/api/edit` 仍可使用，且同样记录历史并保留无关标签字段。

### 编辑弹窗与播放

- 编辑弹窗显示当前内嵌封面，支持上传替换封面（`/api/cover`、`/api/cover/upload`）；封面可回滚，均支持历史与撤销。
- 播放视图：播放时隐藏编辑表单，提供大封面、模糊封面背景、歌词与标签页签、进度拖动、上一首/下一首/播放控制、音量调节、同步滚动歌词与完整标签展示。
- 播放音频使用 96kbps MP3 压缩预览缓存（`audio-cache/`，2GB LRU）以实现快速起播与即时重播；浏览器友好格式通过 HTTP Range 流式传输，FLAC/DSF/DFF/APE/WMA/AIFF 由 ffmpeg 转码（x86 fpk 内置 `bin/ffmpeg`，或自动探测系统 PATH / `--ffmpeg` 参数）。

### 飞牛音乐集成

- 可在「设置 → 飞牛账号配置」或「歌单」中配置飞牛音乐独立账号；服务器地址自动取当前服务器，也可通过 `--fnmusic-*` 参数或 `data-dir/fnmusic.json` 覆盖。
- 曲库卡片、编辑弹窗与播放器显示飞牛收藏状态，支持收藏与取消收藏。
- 歌单管理：新建、删除、加歌、移歌、查看歌单内歌曲。
- 收藏列表与歌单详情支持搜索、分页（每页 50 首，适配上千首歌曲）与列表内直接播放；「播放全部」将整列表加入播放队列并播放第一首。
- 歌单与收藏列表均支持备份与导入（JSON 格式）。
- 歌单封面自动取歌单内第一首具有有效封面的歌曲封面（过滤无效封面 ID，回退至专辑封面）。
- 登录 token 失效时自动使用保存的账号密码重新登录并重试一次；并发请求共享同一次续期。

### 整理与清理

- 重复检测：`GET /api/duplicates`，覆盖重复歌曲与重复专辑；界面直接对比元数据、格式、大小与时长差异。
- 模板整理：`POST /api/organize/preview`（预演）与 `POST /api/organize/apply`（应用）；可用变量 `{artist}`、`{album}`、`{title}`、`{year}`、`{track}`、`{disc}`、`{ext}`、`{format}`、`{filename}`；冲突自动跳过；批次记录进操作历史并可撤销。

### 设置

- 工具栏「设置」入口提供：飞牛音乐账号配置、刮削数据库启用开关（QQ / 酷狗 / 网易云 / 酷我）、歌词与元数据打分权重（标题 / 歌手 / 封面 / 歌词，保存时自动归一化）。
- 设置持久化于 `<data-dir>/settings.json`，重启后保留。

## 运行

### 本地运行

```bash
go build -o musicassistant .
./musicassistant --root /path/to/music --data-dir ./var --port 127.0.0.1:8080
```

访问 `http://127.0.0.1:8080/`。

### 部署为 fnOS 原生应用（Unix socket + iframe）

```bash
./musicassistant \
  --root /vol1/music \
  --socket /var/apps/musicassistant/target/app.sock \
  --base-url /app/musicassistant \
  --data-dir /var/apps/musicassistant/var/data
```

或使用 `build.sh` 打包的 fpk（见「开发」一节）。

### CLI 参数

```text
--root PATH              音乐库根目录，可重复指定
--port HOST:PORT         监听 TCP 地址（本地开发默认 127.0.0.1:8080）
--socket FILE            监听此 Unix socket（fnOS 网关模式）
--base-url /app/name     路由基础路径（fnOS gatewayPrefix）
--data-dir DIR           SQLite DB / 缓存目录
--provider qq,kugou      数据源顺序
--proxy URL              数据源 HTTP 代理（尽力而为）
--overwrite missing      missing | all | replace
--fnmusic-url URL        飞牛音乐地址（如 http://192.168.1.10:5666/music）
--fnmusic-user USER      飞牛音乐独立账号
--fnmusic-pass PASS      飞牛音乐独立账号密码
```

## 开发

### 构建 fpk

```bash
./build.sh            # 同时构建 x86 与 arm
./build.sh x86
./build.sh arm
```

产出 `musicassistant-x86.fpk` 与 `musicassistant-arm.fpk`。

---

## 协议与免责声明

本项目以 **MIT 协议**开源，详见 [LICENSE](LICENSE)。

### 免责声明

**本工具使用的第三方服务**：

- **QQ音乐、酷狗音乐、网易云音乐、酷我音乐**：通过其网页端接口获取歌曲搜索元数据、歌词与专辑封面（非官方公开 API）；
- **LRCLIB**：开源歌词库公开 API；
- **iTunes Search API**：Apple 公开搜索 API。

**可能的法律风险**（由使用者自行承担）：

1. **著作权**：歌词与专辑封面受著作权保护。本工具仅将抓取内容写入您本地的音乐文件供个人私人使用；不得用于商业用途、再分发或公开传播。
2. **服务条款**：调用上述音乐平台的网页接口可能违反相应平台的服务条款；接口可能随时失效或受限。
3. **数据合规**：请勿大规模批量采集；大规模抓取他人平台数据可能涉及《反不正当竞争法》《数据安全法》等法规的风险。
4. **担保免责**：软件按"原样"（AS IS）提供，不包含任何担保；作者不对因使用本软件引起的任何损失、数据问题或法律纠纷承担责任。

### Disclaimer (English)

**Third-party services used by this tool**:

- **QQ Music, Kugou, NetEase, Kuwo**: song search metadata, lyrics and cover art fetched via their web endpoints (unofficial, not public APIs);
- **LRCLIB**: open lyrics library, public API;
- **iTunes Search API**: Apple's public search API.

**Potential legal risks** (borne by the user):

1. **Copyright**: lyrics and cover art are copyrighted works. Content is written only into your local files for personal, private use; no commercial use, redistribution or republication.
2. **Terms of service**: calling the above platforms' web endpoints may violate their terms; endpoints may stop working or be restricted at any time.
3. **Data compliance**: do not mass-scrape; large-scale scraping of third-party platform data may carry risks under the Anti-Unfair Competition Law, Data Security Law, etc.
4. **No warranty**: the software is provided "AS IS", without any warranty; the authors are not liable for any loss, data issues or legal disputes arising from its use.
