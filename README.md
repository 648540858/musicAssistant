# 音乐助手 (MusicAssistant)

Self-hosted music library manager with an embedded Web UI designed for fnOS (飞牛) iframe gateway.

## License & Disclaimer / 协议与免责声明

This project is licensed under the **MIT License** — see [LICENSE](LICENSE).

本项目以 **MIT 协议**开源，详见根目录 [LICENSE](LICENSE) 文件。

### 免责声明

**本工具使用的第三方服务**：
- **QQ音乐、酷狗音乐、网易云音乐、酷我音乐**：通过其网页端接口获取歌曲搜索元数据、歌词与专辑封面（非官方公开 API）；
- **LRCLIB**：开源歌词库公开 API；
- **iTunes Search API**：Apple 公开搜索 API。

**可能的法律风险**（由使用者自行承担）：
1. **著作权**：歌词与专辑封面受著作权保护。本工具仅将抓取内容写入您本地的音乐文件供个人私人使用；不得用于商业用途、再分发或公开传播。
2. **服务条款**：调用上述音乐平台的网页接口可能违反相应平台的服务条款；接口可能随时失效或受限。
3. **数据合规**：请勿大规模批量采集；大规模抓取他人平台数据可能涉及《反不正当竞争法》《数据安全法》等法规的风险。
4. **担保免责**：软件按“原样”（AS IS）提供，不包含任何担保；作者不对因使用本软件引起的任何损失、数据问题或法律纠纷承担责任。

### Disclaimer (English)

**Third-party services used by this tool**:
- **QQ Music, Kugou, NetEase, Kuwo**: song search metadata, lyrics and cover art fetched via their web endpoints (unofficial, not public APIs);
- **LRCLIB**: open lyrics library, public API;
- **iTunes Search API**: Apple's public search API.

**Potential legal risks** (borne by the user):
1. **Copyright**: lyrics and cover art are copyrighted works. Content is written only into your local files for personal, private use; no commercial use, redistribution, or republication.
2. **Terms of service**: using the above platforms' web endpoints may violate their terms; endpoints may stop working or become restricted at any time.
3. **Data compliance**: do not perform mass scraping; large-scale collection of third-party platform data may raise issues under applicable laws (e.g., China's Anti-Unfair Competition Law / Data Security Law).
4. **No warranty**: the software is provided "AS IS" under the MIT license; the authors are not liable for any damages, data loss, or legal disputes arising from its use.

## Features

### Phase 1 — SQLite library model, incremental scan & history
- Songs, artists, albums, field provenance and operations are stored in SQLite (`<data-dir>/library.db`, WAL mode); legacy `index.json` is migrated automatically.
- Incremental scan: unchanged files (same size + mtime) are skipped, changed/new files are re-read and committed in batches, deleted files are removed only after a full traversal; interrupted scans resume without re-reading committed files.
- Field sources track where each tag field came from (`local`, `qq`, `kugou`, `user`).
- Operation history records manual edits, scrapes, metadata writes and organize moves; every operation can be undone from the UI or `POST /api/undo`.

### Phase 2 — Multi-source metadata completion
- Providers: QQ Music and Kugou Music, with per-provider throttling and a 10-minute in-memory cache.
- Candidate comparison: `GET /api/metadata/candidates?path=...` returns top matches from all providers with score and confidence (`high`/`medium`/`low`).
- Field-level preview and apply: choose a candidate, tick fields (title, artist, album, year, lyrics, cover), default only fills missing fields; optional overwrite; atomic tag write and undo snapshot.
- Supported formats: MP3, FLAC, DSF/DFF/APE (ID3-prefixed), WMA (ASF), M4A, OGG, WAV (read), AIF/AIFF (read).
- Legacy `/api/scrape`, `/api/scrapeBatch` and `/api/edit` remain available and now also record history and preserve unrelated tag fields.
- Edit dialog shows the current embedded cover and supports uploading a replacement image (`/api/cover`, `/api/cover/upload`), with history/undo support.
- Edit dialog includes a playback view (hides edit form while playing) with large cover, blurred-cover background, lyrics/tags tabs, progress seek, prev/next/play controls, volume, synced scrolling lyrics and full tag display.
- Playback audio uses a 96kbps MP3 compressed preview cache (`audio-cache/`, 2GB LRU) for fast start and instant replays; browser-friendly formats stream with HTTP Range, FLAC/DSF/DFF/APE/WMA/AIFF are transcoded by ffmpeg (x86 fpk bundles `bin/ffmpeg`; or auto-detected from PATH / `--ffmpeg`).

### 设置
- 工具栏「设置」入口：飞牛音乐独立账号配置、刮削数据库启用选项（QQ / 酷狗 / 网易云 / 酷我）、歌词/元数据打分权重（标题 / 歌手 / 封面 / 歌词，保存时自动归一化）。
- 设置持久化在 `<data-dir>/settings.json`；刮削数据库启用状态和打分配置重启后保留。

### 飞牛音乐集成
- 支持在页面「设置 → 飞牛账号配置」或「歌单」中配置飞牛音乐独立账号（服务器地址自动使用当前服务器，无需填写；也可通过 `--fnmusic-*` 或 `data-dir/fnmusic.json` 覆盖）。
- 曲库卡片、编辑弹窗、播放器显示飞牛收藏状态，并支持收藏 / 取消收藏。
- 支持飞牛歌单管理：新建歌单、删除歌单、歌单加歌、歌单移歌、查看歌单内歌曲。
- 收藏列表与歌单详情支持搜索、分页展示（每页 50 首，适配上千首歌曲的列表）以及列表内直接播放；「播放全部」可将整个列表加入右侧播放列表并播放第一首。
- 歌单列表支持备份/导入（JSON，包含歌单名称与歌曲列表）；收藏页支持收藏列表备份/导入（JSON）。
- 歌单封面自动取歌单内第一首有封面歌曲的封面（过滤无效封面 ID 并回退专辑封面）。
- 登录 token 失效时自动使用保存的独立账号密码重新登录并重试一次；并发请求共享同一次续期。

### Phase 3 — Organize / cleanup
- Duplicate detection: `GET /api/duplicates` (duplicate tracks and albums; UI opens directly and compares metadata, format, size, duration differences).
- Template organize: `POST /api/organize/preview` (dry-run) and `POST /api/organize/apply`; variables `{artist}`, `{album}`, `{title}`, `{year}`, `{track}`, `{disc}`, `{ext}`, `{format}`, `{filename}`; conflicts are skipped; batches are recorded in operation history and can be undone.

## Run locally

```bash
go build -o musicassistant .
./musicassistant --root /path/to/music --data-dir ./var --port 127.0.0.1:8080
```

Open `http://127.0.0.1:8080/`.

## Run as fnOS native app (Unix socket + iframe)

```bash
./musicassistant \
  --root /vol1/music \
  --socket /var/apps/musicassistant/target/app.sock \
  --base-url /app/musicassistant \
  --data-dir /var/apps/musicassistant/var/data
```

## CLI options

```text
--root PATH              music root; repeatable
--port HOST:PORT         listen TCP address (local dev default 127.0.0.1:8080)
--socket FILE            listen on this Unix socket (fnOS gateway mode)
--base-url /app/name     route base path (fnOS gatewayPrefix)
--data-dir DIR           SQLite DB / cache directory
--provider qq,kugou      provider order
--proxy URL              provider HTTP proxy (best-effort)
--overwrite missing      missing | all | replace
--fnmusic-url URL        飞牛音乐地址（如 http://192.168.1.10:5666/music）
--fnmusic-user USER      飞牛音乐独立账号
--fnmusic-pass PASS      飞牛音乐独立账号密码
```

## Package layout (`musicassistant/`)

```text
musicassistant/
├── manifest
├── ICON.PNG / ICON_256.PNG
├── config/privilege, config/resource
├── wizard/install
├── app/
│   ├── bin/musicassistant
│   └── ui/config, ui/images/
└── cmd/ (main, install/upgrade/uninstall/config lifecycle scripts)
```

## Build fpk

```bash
./build.sh            # builds both x86 and arm
./build.sh x86
./build.sh arm
```

Produces `musicassistant-x86.fpk` and `musicassistant-arm.fpk`.
