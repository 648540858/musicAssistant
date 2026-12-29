# MusicAssistant 内嵌前端盘点文档（Vue 3 + Vite 迁移调研）

> 调研时间：2026-12-24。项目：`/home/lin/GolandProjects/musicAssistant`（Go module `musicassistant`）。
> 本文档所有行号均指向当前代码；`js()` 中的 JS 以 Go 原始字符串存放于 `internal/app/web.go:2050-7963`，下文 JS 行号 = 该区间内的**物理行号**（已换算）。

---

## 0. 代码结构总览

| 文件 | 行数 | 职责 |
|---|---|---|
| `internal/app/web.go` | 8818 | 页面/样式/脚本全部内嵌 + HTTP 路由 |
| `internal/app/iconfont.go` | 13 | `//go:embed assets/icons.css` → `iconFontCSS()`（:11） |
| `internal/app/trim_sdk.go` | — | `//go:embed assets/trim-web-app.js`（@trimjs/web-app 0.7.0，MIT，52128 字节） |
| `internal/app/assets/icons.css` | 42（超长行） | 34 个 Lucide 图标（CSS mask + data:URI） |
| `internal/app/assets/trim-web-app.js` | 1 | 飞牛（fnOS）宿主 SDK |
| `internal/app/assets/Lucide-LICENSE.txt` | — | 图标许可证 |
| `internal/app/*.go`（共 31199 行） | — | 后端 API handler |

`web.go` 内部关键函数：

| 函数 | 行号 | 说明 |
|---|---|---|
| `serveApp` | 726–984 | **全部路由**（switch on `relativePath`，无 `http.HandleFunc`） |
| `songToMap` / `songToMapWithSources` | 357 / 361 | 歌曲 JSON 结构 |
| `page()`（`indexHtml`） | ~1016 | HTML 骨架：`<!doctype html>` + 内联 `<style>css()</style>` + `body()`；head 内有一段内联脚本按 `prefers-color-scheme` 预设 `document.documentElement.dataset.theme` |
| `css()` | 1019–1906 | 全部样式（888 行），末尾 :1904 拼接 `` ` + iconFontCSS() `` |
| `body()` | 1907–2049 | 页面 DOM 骨架 |
| `js()` | 2050–7963 | 全部应用逻辑（原生 JS，字符串拼 HTML） |
| `escapeHtml` | 7964 | |
| `scrapeHandler` | 7971 | 旧版单曲刮削（前端已不调用，走 candidatesJob） |
| `missingTagsHandler` | 8095 | 批量打标（增量刮削）歌曲清单 |
| `scrapeBatchHandler` | 8147 | 旧版批量刮削（前端已不调用） |
| `editHandler` | 8561 | 元数据写入 |

**歌曲 JSON 结构**（`songToMapWithSources`，web.go:361）：
`{path, title, artist(未知歌手时显示"未知歌手"), album, year, track, disc, duration, size, format, sampleRate, mtime, hasCover, hasLyrics, unknownArtist, scrapeStatus, sources(字段来源 map), updated}`

---

## 1. 功能清单

### 1.1 曲库列表（卡片视图）——核心主界面
- **触发入口**：页面加载时 `load()`（js:3552）→ `loadSongsPage(false)`（js:3962）；`#cards` 容器（body()）。
- **主要交互**：
  - 搜索框 `#q`（onchange/Enter → `reloadSongs()` js:4056）；
  - 排序 `custom-select#sortControl`（field: title/time × dir: asc/desc，`sortState()` js:3756）；
  - 筛选 `custom-select#filterControl`（全部/incomplete/title/artist/lyrics/cover/album/year/track/disc，`initCustomSelect` js:3806）；
  - 歌手侧栏联动筛选（`#artistChip`，`selectArtistKey` js:3740）；
  - 无限滚动分页：`pageSize=200`，`maybeAutoLoadMore()`（js:3953）+ `window.scroll` 监听 `onListScroll`（js:7887）+ `#pager`/`#pagerInfo`；`listSeq` 防陈旧响应；`X-Total-Count` 响应头取总数；
  - 卡片 `buildCard(s)`（js:3894）含封面（`/api/cover?path=`）、标题/歌手/专辑/时长/大小/格式、四个操作按钮：编辑（`makeEdit`→`openEdit`）、刮削（`makeCand`→`openCandidate`）、播放（`makePlay`→`openPlayer`）、下载（`window.location.href=base+'/api/download?path='`）；
  - 卡片选择：`selectCard`（js:4047）、`cardElByPath` 映射、`findCardByPath`（js:4041）、`pickSelectionBeforeDelete`（js:4412，删除前收集选中）；事件委托 `initCardDelegation`（js:4087）。
- **依赖 API**：`GET /api/songs`（js:3993）、`GET /api/songOffset`（js:4071，列表刷新后定位当前歌曲）、`GET /api/cover?path=`（封面）、`GET /api/download?path=`（下载）。
- **全局状态**：`songCache`、`pageSize`、`loadedCount`、`totalCount`、`listLoading`、`listSeq`、`visiblePaths`、`selectedSongPath`、`cardElByPath`、`selectedCardEl`。

### 1.2 歌手侧栏（artist sidebar）
- **触发入口**：头部按钮 `#artistBtn` → `toggleArtistSidebar()`（js:3582）；`initArtistSidebar()`（js:3572）。
- **主要交互**：搜索框 `#artistSideQ`（oninput/Escape 清空）、列表 `#artistSideList`（头像+歌手名+歌曲数+封面）、点击 `.artist-item` → `selectArtistKey(key)` 联动主列表筛选、`#artistSideRefreshBtn` 刷新、`#artistChip` 显示/清除当前筛选、移动端 `isMobileLayout()`（innerWidth≤900）控制遮罩 `updateSideBackdrop`（js:3568）。
- **依赖 API**：`GET /api/artists`（`fetchArtistStats` js:3619，promise 缓存 `artistStatsPromise`；`artistRenderToken` 防竞态）。
- **全局状态**：`artistSideOpen`、`artistSideData`、`artistSideLoaded`、`selectedArtistKey`、`artistStatsPromise`、`artistRenderToken`。

### 1.3 文件浏览侧栏（folder sidebar）
- **触发入口**：`#folderBtn` → `toggleFolderSidebar()`（js:6675）；`closeFolderSidebar`（js:6687）、`goBackFolder`（js:6703，`folderNavStack`）。
- **主要交互**：面包屑 `renderFolderBreadcrumb`（js:6756）、目录/文件列表 `renderFolderList`（js:6793）、`FOLDER_PAGE_SIZE=200` 滚动加载（`folderMaybeLoadMore` js:6812 / `folderLoadMorePage` js:6817）、点击目录行进入、点击歌曲行 `openEditFromFolder`（js:6842，先 `/api/song` 再打开编辑弹窗）、`currentFolderFilter` 过滤、`folderReqSeq` 防竞态。
- **依赖 API**：`GET /api/folders?path=&offset=&limit=`（`folderUrl` js:6708；js:6727、js:6822 两处调用）。
- **全局状态**：`folderSidebarOpen`、`folderCurrentPath`、`currentFolderFilter`、`folderNavStack`、`folderReqSeq`、`folderLoadPath`、`folderEntries`、`folderTotal`、`folderTotalDirs`、`folderTotalFiles`、`folderHasMore`、`folderLoadingMore`、`folderScrollPending`、`FOLDER_PAGE_SIZE`。

### 1.4 编辑弹窗（edit modal）
- **触发入口**：卡片「编辑」按钮 → `openEdit(p)`（js:4195）；文件浏览侧栏歌曲行 → `openEditFromFolder`（js:6842）。
- **主要交互**：
  - `GET /api/song?path=`（js:4202）拉取 song+tag+sources+preview_bitrate/preview_transcoded；
  - 表单字段 title/artist/album/year/track/disc/lyrics（textarea）+ 封面区（上传/候选/重置 `resetEditField` js:4384、`editFieldBaseline` js:4369）；
  - 歌词视图解析 `parseLyricsForView`（js:4214）、时间偏移 `shiftLyricsTimestamps`（js:4241）、`fmtAudioTime`（js:4263）；
  - 保存 `saveEditedSong`（js:4452）→ `POST /api/edit`（form-urlencoded，js:4466；播放器内保存另有一处 js:5826）；
  - 草稿 `saveEditDraft`（js:4275）+ `editDraft`/`fmtEditDate`（js:4284）；
  - 候选应用 `selectEditCandidate`（js:4494）、`scrapeIntoEdit`（js:4517）打开刮削弹窗；
  - 删除当前歌曲 `deleteCurrentSong`（js:4425，appConfirm 确认 → `/api/delete`）；
  - 卡片同步 `updateCardFromSong`（js:4391）。
- **依赖 API**：`/api/song`、`/api/edit`、`/api/delete`、`/api/cover/upload`、`/api/metadata/*`（经刮削弹窗）。
- **全局状态**：`currentEditData`、`editDraft`、`editScrape`、`editChosen`、`editCoverFromCandidate`、`visiblePaths`。

### 1.5 刮削弹窗（scrape modal，单首歌）
- **触发入口**：卡片「刮削」→ `openCandidate(p)`（js:4115）；编辑弹窗/播放器内「刮削」→ `scrapeIntoEdit`（js:4517）/`scrapeIntoPlayer`（js:5691）→ `openScrapeModal`（js:4535）。
- **主要交互**：
  - 表单值可参与搜索（`use_form=1`）；`fetchScrapeCandidates`（js:4915）先 `POST /api/metadata/candidatesJob/start`（js:5005），再**轮询** `/api/metadata/candidatesJob/status?id=&after=`（js:4942，增量 seq，`scrapeModalReqSeq`/重试计数）；关闭时 `candidatesJob/cancel`（js:4549/4902/4921）；
  - 候选卡片 `renderScrapeModalCandidates`（js:4840）、选择 `selectScrapeCandidate`（js:5023）、字段级应用 `applyCandidateFieldsToEdit`（js:4662）/`applyCandidateFieldsToPlayer`（js:5702）、封面/歌词单独应用 `applyPlayerCoverCandidate`（js:5746）/`applyPlayerLyricsCandidate`（js:5731）/`applyPlayerScrapeCandidate`（js:5758）；
  - 候选二次编辑器 `openScrapeCandidateEditor`（js:4577）/`renderCandEditor`（js:4589）/`confirmCandEditorSelection`（js:4642）；
  - 歌词/封面过滤开关 `scrapeModalLyricsOnly`/`scrapeModalCoverOnly`；
  - 简单模式候选 `openCandidate` 走同步 `GET /api/metadata/candidates`（js:4117）+ `POST /api/metadata/apply`（js:4166）。
- **依赖 API**：`/api/metadata/candidates`、`/api/metadata/candidatesJob/{start,status,cancel}`、`/api/metadata/apply`、`/api/cover/candidate?provider=&id=&url=`、`/api/coverPreview?provider=&id=&cover_url=`。
- **全局状态**：`scrapeModalContext`、`scrapeModalPath`、`scrapeModalCandidates`、`scrapeModalAllCandidates`、`scrapeModalQuery`、`scrapeModalLyricsOnly`、`scrapeModalCoverOnly`、`scrapeModalValues`、`scrapeModalReqSeq`、`scrapeModalJobId`、`scrapeModalJobRunning`、`candEditorCandidate`、`candCache`。

### 1.6 播放器弹窗（player modal）+ 底部播放条（playbar）+ 播放队列面板
- **触发入口**：卡片「播放」→ `openPlayer(path, opts)`（js:5066）；`#playbar`（body()）常驻底部；`#playlistPanel` 队列面板 `togglePlaylistPanel`（js:5233）。
- **主要交互**：
  - 音频源：全局唯一 `<audio id="sharedAudio">`（js:4193 缓存引用），`src = base+'/api/audio?path='+encodeURIComponent(p)`；
  - 播放控制 `togglePlayerPlay`（js:5634）、`seekPlayerBy`（js:5647）、`playerDuration`（js:5551）、`updatePlayerProgress`（js:5578）；
  - 歌词：`playerLyrics` 解析、高亮 `updatePlayerLyricHighlight`（js:5664）、手动滚动暂停自动跟随（`playerLyricManualScrollTs`，15s 窗口 `PLAYER_LYRIC_MANUAL_SCROLL_MS`）、歌词偏移 ±（`adjustPlayerLyricOffset` js:5534，**localStorage 持久化** `ma_player_lyric_offsets_v1`）；
  - 播放失败恢复 `recoverPlayerAudio`（js:5596）+ `showPlayerError`（js:5625）+ 轮询 `GET /api/audioError?path=`（js:5630/5908）；
  - 上一首/下一首 `getNeighborPath`（js:5041）、队列 `playQueueAdd`（js:5208）/`renderPlaylist`（js:5213）；
  - 最小化 `minimizePlayer`（js:5274）/`restorePlayer`（js:5281）；从编辑进入 `playerFromEdit`、返回 `backToEdit`（js:5871）；切换歌曲 `switchPlayerSong`（js:5868）；
  - 播放器内保存元数据 `savePlayerData`（js:5787，另一处 `POST /api/edit` js:5826）、播放器内刮削（见 1.5）、播放器内上传封面 `uploadCover`（js:5912）、播放器内删除 `deleteCurrentPlayerSong`（js:5136）；
  - tab 切换 `setPlayerTab`（js:5564，lyrics/tags 视图 `renderPlayerView` js:5317）；压缩码率提示 `previewBitrateLabel`（js:5479）。
- **依赖 API**：`/api/audio?path=`、`/api/song?path=`（js:5086/5194/5880）、`/api/edit`、`/api/audioError?path=`、`/api/cover/upload`、`/api/delete`、`/api/metadata/*`。
- **全局状态**：`playerOpen`、`isPlayerMode`、`playerData`、`playerSeq`、`playerLyrics`、`playerLyricActive`、`playerLyricManualScrollTs`、`playerLyricAutoScrolling`、`playerLyricAutoScrollTimer`、`playerSeeking`、`playerLoading`、`audioRecoveryAttempts`、`lastAudioTime`、`playerTab`、`sharedAudio`、`playerMinimized`、`playQueue`、`playlistOpen`、`currentAudioPath`、`playerFromEdit`、`playerScrapeSavedPath`。

### 1.7 飞牛（fnOS）音乐集成视图（分栏 split view + 歌单面板）
- **触发入口**：工具条 `#fnPlaylistBtn` → `openFnMusicView()`（js:3061）；配置弹窗 `openFnConfigModal()`（js:3018）。
- **主要交互**：
  - 分栏布局 `.fn-split-*`：左栏收藏/歌单列表（`fnRenderSplitList` js:2511、`renderFnRightPane` js:2436、`fnRenderRightHead` js:2470），右栏选中项详情（歌单曲目 / 收藏列表）；
  - 收藏：`toggleFnFavorite`（js:2724）→ `/api/fnmusic/favorites/add|remove`（js:2617 区域）；本地映射 `fnFavPaths`/`fnFavBusy`；卡片收藏按钮 `makeFnFav`（js:3543）；
  - 歌单：`fnCreatePlaylist`（js:2756）、删除（js:2504）、曲目列表 `fnLoadSelectedPlaylistTracks`（js:2543）、添加曲目 `fnAddPathToPlaylist`（js:2742，含未匹配提示）、移除（js:2631）、歌单选择器 `openFnPlaylistPicker`（js:3496）；
  - 队列联动：`fnQueuePushFromTrack`（js:2406）、`fnPlayAllFromScope`（js:2414）把飞牛曲目加入本地播放队列；
  - 备份导入导出：`fnExportPlaylistBackup`（js:2868）/`fnExportAllPlaylists`（js:2879）/`fnImportPlaylistsText`（js:2843）/`fnExportFavoritesBackup`（js:2913）/`fnImportFavoritesText`（js:2888），导入进度条 `fnStartImportProgress`（js:2812，轮询 `/api/fnmusic/import/progress?kind=`）；文件读取 `fnReadTextFile`（js:2801）、下载 `fnDownloadJson`（js:2792）、`fnDateStamp`（js:2787）；
  - 封面：`fnCoverUrl`（js:2647，`/api/fnmusic/cover?coverId=&size=`）、`fnCoverHtml`（js:2783）；
  - 分页/搜索：`FN_PAGE_SIZE=50`、`fnPagerHtml`（js:2384）、`fnFilterTracks`（js:2395）、`fnPathKey`（js:2640）；
  - 登录配置：`openFnConfigModal` POST `/api/fnmusic/config`（js:3040/3234 两处）。
- **依赖 API**：`/api/fnmusic/status`、`/api/fnmusic/config`（GET/POST）、`/api/fnmusic/favorites`（`?refresh=1`）、`/api/fnmusic/favorites/add|remove`、`/api/fnmusic/playlists`（`?refresh=1`）、`/api/fnmusic/playlists/create|delete`、`/api/fnmusic/playlists/tracks`、`/api/fnmusic/playlists/tracks/add|remove`、`/api/fnmusic/playlists/export`、`/api/fnmusic/playlists/import`、`/api/fnmusic/favorites/export|import`、`/api/fnmusic/import/progress`、`/api/fnmusic/cover`。
- **全局状态**：`fnStatus`、`fnFavPaths`、`fnFavBusy`、`fnFavItems`、`fnPlaylistsCache`、`fnSelKind`、`fnSelGuid`、`FN_PAGE_SIZE`、`fnFavPage`、`fnFavQuery`、`fnPlDetailGuid`、`fnPlDetailInfo`、`fnPlDetailTracks`、`fnPlDetailPage`、`fnPlDetailQuery`、`fnPlQuery`、`fnSectionDelegationDone`、`fnPlaylistBtnEl`。

### 1.8 设置页（settings modal，分区 tab）
- **触发入口**：工具条 `#settingsBtn` → `openSettings()`（js:3069）。
- **主要交互**：
  - `GET /api/settings` + `GET /api/fnmusic/config`（Promise.all，js:3071）→ `renderSettingsModal`（js:3078）；导航 tab `setActiveNavTab`（js:3156）/`scrollToSectionTab`（js:3161）；
  - 数据源与权重区：`readWeight`（js:3205）/`updateWeightSum`（js:3211，权重和>0 才保存）→ 防抖 `bindScrapeAutoSave`（js:3375）POST `/api/settings`（js:3393，body `{providers:[],score_weights:{title,artist,cover,lyrics}}`）；
  - 音乐库目录区 `bindSetLibrary`（js:3256）：`applyLibraryRoots`（js:7432）→ POST `/api/library-root`（js:7433）；授权目录候选 `checkPerm`（js:3349）→ `GET /api/permissionProblems`（js:3352）与 `/api/library-dir-options`；`pickResultToPath` 处理授权弹窗结果；扫描联动 `watchLibraryScan`（js:7451）轮询 `/api/scanStatus`；
  - 播放/转码/重复优先级区 `bindAudioAutoSave`（js:3410）→ POST `/api/audioSettings`（js:3432，body `{preview_bitrate,transcode_formats,duplicate_priority}`）；码率说明 `updateDupPriorityDesc`（js:3443）；
  - 历史记录保留区 `bindHistoryAutoSave`（js:3465）→ POST `/api/settings/history`（js:3480，body `{history_retention_days}`）；
  - 飞牛配置区 `bindSetFnSave`（js:3222）→ POST `/api/fnmusic/config`（js:3234）。
- **依赖 API**：`/api/settings`、`/api/audioSettings`、`/api/settings/history`、`/api/library-root`、`/api/library-dir-options`、`/api/permissionProblems`、`/api/scanStatus`、`/api/fnmusic/config`。
- **全局状态**：无专属全局（弹窗内局部）；共享 `trimSDKPromise`。

### 1.9 扫描（库扫描 + 进度）
- **触发入口**：工具条 `#scanBtn` → `doScan()`（js:5930）；设置页改库根后 `watchLibraryScan`（js:7451）。
- **主要交互**：POST `/api/scan`（js:5935，已运行返回 `{started:true,already:true}`）→ 轮询 `GET /api/scanStatus`（js:5937/7453）更新 `#scanProgress`（phase/`#scanProgressPct`/`#scanProgressFill`，`updateScanProgress` js:5964、`resetScanProgress` js:5958、`scanProgressPhase` js:5957）；取消 `#cancelScanBtn` → `/api/scanCancel`（js:5987）。
- **依赖 API**：`/api/scan`、`/api/scanStatus`、`/api/scanCancel`。
- **全局状态**：`scanProgressPhase`（+ DOM 元素引用）。

### 1.10 统计面板（stats modal）
- **触发入口**：工具条 `#statsBtn` → `openStats()`（js:6014）。
- **主要交互**：`GET /api/stats`（js:6016）→ `renderStatsModal`（js:6032，环形图 `statDonutHtml` js:6005、柱状条 `statBarColor` js:6004、动画 `animateStatsCharts` js:6071）；`statMetaDefs`（js:5992）定义指标；「查看歌曲明细」`showStatsSongs(filter)`（js:6166）→ 分页列表 `statLoadSongs`（js:6182）`GET /api/statsSongs`（js:6185，参数由 `statListArgs` js:6152 组装），分页状态 `statListFilter/statListPage/statListPageSize/statListTotal`。
- **依赖 API**：`/api/stats`、`/api/statsSongs`。
- **全局状态**：`lastStatsData`、`statMetaDefs`、`statListFilter`、`statListPage`、`statListPageSize`、`statListTotal`。

### 1.11 日志视图（logs modal）
- **触发入口**：工具条按钮（body() 工具条内）→ `openLogs()`（js:6228）。
- **主要交互**：`GET /api/logs?type=scan|app&tail=500`（js:6253）渲染 `#logModalBody`；类型切换 `loadLogs(type)`（js:6250，`currentLogType` js:6227）；下载按钮 → `window.location.href=base+'/api/logs/download?type='+...`（js:6243）。
- **依赖 API**：`/api/logs`、`/api/logs/download`。
- **全局状态**：`currentLogType`。

### 1.12 删除确认 / 批量删除 / 回收站
- **触发入口**：卡片/播放器删除（1.4/1.6）；重复检测删除（1.15）；回收站 `#trashBtn` → `openTrashModal()`（js:7692）。
- **主要交互**：
  - 单删：`appConfirm`（js:2321）确认 → `POST /api/delete?path=`（js:4432/5147）；
  - 批删：`POST /api/deleteBatch`（js:7282/7398，body `{paths:[]}`）+ 轮询 `GET /api/deleteBatch/progress`（js:7044）进度条（`dupDeleteProgressStart/Stop` js:7028/7052 区域复用）；
  - 回收站：`trashFetch`（js:7700）`GET /api/trash?page=&size=&q=`、`renderTrashShell`（js:7717）/`renderTrashList`（js:7774）分页 `trashPage/trashSize/trashQuery/trashLastData`；单条恢复 `POST /api/trash/restore`（js:7826 与 7870 区域，body `{paths:[p]}`，含试听按钮 `openPlayer`）；`POST /api/trash/restoreAll`（js:7744）、`POST /api/trash/empty`（js:7761）均经 appConfirm。
- **依赖 API**：`/api/delete`、`/api/deleteBatch`、`/api/deleteBatch/progress`、`/api/trash`、`/api/trash/restore`、`/api/trash/restoreAll`、`/api/trash/empty`。
- **全局状态**：`visiblePaths`（选中集）、`trashQuery`、`trashLastData`、`trashPage`、`trashSize`、`historyOps`（回收站条目也出现在历史视图）。

### 1.13 操作历史 / 撤销（history modal）
- **触发入口**：工具条历史按钮 → `openHistory()`（js:7487）。
- **主要交互**：`GET /api/history?limit=50&offset=`（js:7526）→ `renderHistory`（js:7551，`histTypeInfo` js:7473 按类型渲染 chip/摘要/移动明细 `hist-move-line`）；过滤 `historyMatches`（js:7541，`historyFilter`/`historyQuery`）；分页 `historyTotal/historyHasMore`；撤销 `undoOp(id)`（js:7636）→ `POST /api/undo?id=&continue_error=`（js:7666）+ 轮询 `GET /api/undo/progress`（js:7657）进度条；清空历史 `POST /api/history/clear`（js:7508）。
- **依赖 API**：`/api/history`、`/api/undo`、`/api/undo/progress`、`/api/history/clear`。
- **全局状态**：`historyOps`、`historyFilter`、`historyQuery`、`historyTotal`、`historyHasMore`。

### 1.14 批量打标 / 增量刮削任务（batch tag modal）
- **触发入口**：工具条 `#batchBtn` → `openBatchTagModal()`（js:6261）。
- **主要交互**：字段选择 `btSelectedFields`（js:6289，`btFieldDefs` js:6260：title/artist/album/year/track/disc/lyrics/cover）；当前列表筛选条件带入（`currentListFilterState` js:6298 / `currentListFilterSummary` js:6306 / `appendCurrentListFilterParams` js:6327）；歌曲清单 `GET /api/missingTags?fields=&scope=&...`（js:6359）；启动任务 `startIncrementalTagging`（js:6492）→ `POST /api/scrapeJob/start`（js:6511）；轮询 `GET /api/scrapeJob/status`（js:6441 `pollScrapeJob` + js:6468 `checkExistingScrapeJob` 启动时检查已有任务）；进度条 `btSetProgress`（js:6388）/`btSetRunningUI`（js:6399）/`btFailed`（js:6409）/`btApplyJobDone`（js:6416）；停止 `stopIncrementalTagging`（js:6370）→ `/api/scrapeJob/cancel`（js:6375）。
- **依赖 API**：`/api/missingTags`、`/api/scrapeJob/{start,status,cancel}`。
- **全局状态**：`scrapeJobActive`、`scrapePollTimer`、`scrapePollToken`、`scrapePollRetries`。

### 1.15 文件整理（organize）+ 重复检测（tools modal）
- **触发入口**：工具条 `#organizeBtn` → `openOrganize()`（js:6568）；`#toolsBtn` → `openTools()`（js:6865，重复检测 tab）。
- **主要交互**：
  - 整理：模板预设 `orgPresets`（js:6535）/示例 `orgSample`（js:6545）/`orgExample`（js:6546）/`updateOrgExample`（js:6557）；`POST /api/organize/preview`（js:6601，body `{template}`）预览变更；`POST /api/organize/apply`（js:6637）+ 轮询 `GET /api/organize/progress`（js:6629，`orgStopPoll/orgUpdateBar/orgPoll` js:6618 区域）；
  - 重复检测：`dupStartDetect`（js:6879）→ 轮询 `GET /api/duplicates/progress`（js:6890）→ `GET /api/duplicates`（js:6902）→ 概览 `renderDupSummary`（js:6966）/明细 `renderDupDetail`（js:7241，`dupTrackCardHtml` js:7104 / `dupAlbumCardHtml` js:7164，滚动追加 `dupLoadMoreDetail` js:7201，自动滚动绑定 `dupBindAutoScroll` js:7190）；模式 `dupViewMode`（summary/detail）；逐首删除 `dupDeleteOne`（js:7274，带动画 `dupAnimateRowOut`/`dupAnimateDeletedRows`/`applyDeletedPaths` js:7300/7325/7360）；批量删推荐项 `dupDeleteAllFromSummary`（js:7058）→ `POST /api/duplicates/deleteAll`（js:7070）+ `deleteBatch/progress` 轮询；差异高亮 `dupHasDiff`/`dupFieldHtml`（js:6930/6938）、建议保留 `dupProtectedPathsFromGroups`（js:6951）、图例 `dupTrackLegendHtml`/`dupAlbumLegendHtml`（js:7097/7098）。
- **依赖 API**：`/api/organize/preview|apply|progress`、`/api/duplicates|detail|deleteAll|progress`、`/api/deleteBatch`。
- **全局状态**：`dupViewMode`、`dupSummary`、`dupDetail`、`dupDetailPage`、`dupDetailPageSize`、`dupDetailLoadedPages`、`dupAutoLoading`、`dupTrackLegendRendered`、`dupAlbumLegendRendered`、`dupScrollHandler`、`dupDetecting`、`dupGen`、`dupDeletePollTimer`、`dupDeletePollSeq`。

### 1.16 通用弹窗系统 / 确认对话框 / Toast / 主题
- `openModal(title, html, boxClass)`（js:2119）/`closeModal`（js:2137）：单一 `#modal` 容器 + `modalZTop`（js:2112）层叠 + `raiseModalOverlay`（js:2113）+ **拖拽**（`modalDragState`/`resetModalDrag` js:2174/`clampModalDrag` js:2180/`applyModalDrag` js:2205/`clampAllModalDrags`/`onModalDragMove`/`onModalDragEnd`）+ `modalScrollChain`（js:2153）。
- `openAppDialog`（js:2268）/`closeAppDialog`（js:2310）/`appConfirm`（js:2321）/`appAlert`（js:2325）：Promise 化确认框（`#appDialogModal`，含 checkbox `appDialogChecked`）。
- `showToast`（js:2101，`toastTimer` js:2100）、`setStatus`（js:2099）、`loadingHtml`/`loadingInline`（js:2109/2110）、`esc`（js:2108）。
- 主题：`applyTheme(theme)`（js:7922，设置 `document.documentElement.dataset.theme` + `colorScheme`）；`initHostTheme()`（js:7927）优先飞牛 SDK（`getPlatformConfig().theme`、`sdk.$on('os/theme')`），回退 `matchMedia('(prefers-color-scheme: light)')` 监听；`html.trim-host` 时背景透明。
- 网关认证过期：`showGatewayAuthExpired()`（js:2061）/`reloadAfterGatewayAuthExpired()`（js:2069）——检测 iframe 同源宿主（`window.top.location.origin===window.location.origin`，js:2071 区域）后整页 reload。

---

## 2. API 端点全表

路由注册方式：**无 `http.HandleFunc`**；`serveApp(a, w, req)`（web.go:726–984）对 `relativePath(a, req.URL.Path)` 做 `switch` 精确匹配。前端统一经 `api(path, opts)`（js:2078，`fetch(base+path, {cache:'no-store', ...opts})`）与 `fnApiJson(path, opts)`（js:2651，基于 api 的 JSON 封装）调用；`base = window.location.pathname.replace(/\/$/,'')`（js:2052）。

### 2.1 页面与基础

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/` | GET | — | HTML（`indexHtml` = page+css+body+js 内联） | serveApp:737 | 浏览器直载 |
| `/api/health` | GET | — | `{ok:true}` | serveApp:739 | — |
| `/api/config` | GET | — | `{roots,dataDir,providers,overwrite,proxy,baseUrl,updatedAt}` | serveApp:740 | —（旧版遗留） |
| `/trim-web-app.js` | GET | — | JS SDK（`trimWebAppSDK`，Cache-Control 86400） | serveApp | `<script>` 由宿主/页面引入 |
| `/favicon.ico` | GET | — | 空 HTML | serveApp | — |

### 2.2 曲库列表与歌曲

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/songs` | GET | `q,artist,sort,dir(desc),folder,filter,limit,offset` | **数组**（songToMap 列表）+ 响应头 `X-Total-Count` | serveApp:800 → `listSongs` | `loadSongsPage` js:3993 |
| `/api/song` | GET | `path` | `{ok,song,tag,sources,preview_bitrate,preview_transcoded}`；索引未命中时回退 `trashPreviewSong`（回收站试听，不落库） | serveApp:790 内联 | `openEdit` js:4202、`openPlayer` js:5086、`refreshEditAfterPlayerScrape` js:5194、`switchPlayerSong` js:5880、`openEditFromFolder` js:6845 |
| `/api/songOffset` | GET | `path,q,artist,sort,dir,folder,filter` | `{offset,total}`（当前列表过滤下该歌曲的序号） | serveApp:823 内联 | `reloadSongs` js:4071 |
| `/api/artists` | GET | — | 歌手统计数组（`artistStats(a)`） | serveApp:846 → `artistStats` | `fetchArtistStats` js:3622 |
| `/api/folders` | GET | `path,offset,limit(≤1000,默认300)` | `{dirs,files,totalDirs,totalFiles,hasMore, songMap...}`（隐藏文件/symlink 跳过；越界 403） | `foldersHandler` folder.go:31 | `loadFolder` js:6727、`folderLoadMorePage` js:6822 |

### 2.3 编辑与元数据

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/edit` | POST | **JSON 或 form-urlencoded**（web.go:8561 双格式）：`path,title,artist,album,year,track,disc,lyrics,overwrite(all|replace),coverUrl,coverProvider,coverId`；参数取值顺序 json→form→query | 成功 `{ok, path,...}`；无变更 `{ok:true,noop:true,path}`（FLAC 顺序修复特例）；封面拉取失败 502 | `editHandler` web.go:8561 | `saveEditedSong` js:4466、`savePlayerData` js:5826 |
| `/api/metadata/candidates` | GET | `path,limit(默认6),lyrics(1|true),use_form=1 时附 title/artist/album/year/track/disc` | `{path,query,song,current,sources,candidates:[ProviderResult]}` | `candidateHandler` metadata.go:380 | `openCandidate` js:4117 |
| `/api/metadata/apply` | POST | JSON `{path,provider,id,title,artist,album,year,track,disc,duration,cover_url,fields:[],overwrite}`（≤1MB） | 写入结果（`metadataApplyRequest` metadata.go:404） | `metadataApplyHandler` metadata.go:435 | `applyCandidate` js:4166 |
| `/api/metadata/candidatesJob/start` | POST | query `path,limit(1..15,默认6),lyrics`（`resolveCandidateJobSong`） | `{id,query,limit}`；搜索词为空返回 `{id:"",error}` | `candidateJobStartHandler` candidate_job.go:106 | `fetchScrapeCandidates` js:5005 |
| `/api/metadata/candidatesJob/status` | GET | `id,after(增量游标)` | `{id,running,done,canceled,seq,candidates:[after..],error?}` | `candidateJobStatusHandler` candidate_job.go:156 | `pollJob` js:4942 |
| `/api/metadata/candidatesJob/cancel` | GET/POST | `id` | `{ok,cancelling}`；不存在 `{ok:true,cancelling:false}` | `candidateJobCancelHandler` candidate_job.go:189 | js:4549、js:4902、js:4921 |
| `/api/scrape` | GET | 旧版单曲刮削 | — | `scrapeHandler` web.go:7971 | **前端未调用**（遗留） |
| `/api/scrapeBatch` | — | 旧版批量 | — | `scrapeBatchHandler` web.go:8147 | **前端未调用**（遗留） |
| `/api/missingTags` | GET | `fields,scope,unknown,skip_complete,overwrite,q,artist,folder,filter` | 待打标歌曲清单+字段缺失信息 | `missingTagsHandler` web.go:8095 | `startIncrementalTagging` js:6359 |
| `/api/scrapeJob/start` | POST | query `fields,scope,unknown,limit,provider,overwrite,skip_complete,q,artist,folder,filter`；运行中 409 | 任务启动信息（`scrapeJobStartHandler` scrape_job.go:76） | scrape_job.go:76 | js:6511 |
| `/api/scrapeJob/status` | GET | — | 任务快照 `{running,...,fieldCounts,...}` | `scrapeJobStatusHandler` scrape_job.go:52 | js:6441、js:6468 |
| `/api/scrapeJob/cancel` | POST | — | `{ok,cancelling}` | `scrapeJobCancelHandler` scrape_job.go:56 | js:6375 |

### 2.4 封面与音频

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/cover` | GET | `path` | 图片字节（文件缓存；无封面 404 文本；权限错误 403） | `coverGetHandler` cover.go:98 | 卡片/弹窗 `<img src>` |
| `/api/cover/upload` | POST | `path` query + multipart（字段 `file` 或 `cover`）或原始图片 body；≤12MB；仅 JPG/PNG/GIF/WEBP/BMP | `{ok,operation_id,updated_fields:["cover"],song}` | `coverUploadHandler` cover.go:142 | `uploadCover` js:5916 |
| `/api/cover/candidate` | GET | `provider,id,url` | 候选封面图片（`Cache-Control: public,max-age=3600`） | `candidateCoverGetHandler` cover.go:233 | 刮削候选 `<img>` |
| `/api/coverPreview` | GET | `provider,id,cover_url` | 同上（内存缓存 200 条/1h） | `coverPreviewHandler` cover.go:283 | 候选预览 `<img>` |
| `/api/audio` | GET | `path` | 音频流；勾选转码格式时经内置 go-astiav 转码为 OGG/Opus 缓存（`audioCacheDir`，等待最多 8s 获得 Content-Length 以便 seek；超时后流式跟随 part 文件，`Accept-Ranges: none`）；!cgo 构建 501；回收站文件允许试听 | `audioStreamHandler` audio.go:395 | `sharedAudio.src`（`openPlayer`/`switchPlayerSong`/队列播放） |
| `/api/download` | GET | `path` | 原始文件下载（`http.ServeContent` 支持 Range；`filename*` UTF-8 文件名） | `audioDownloadHandler` audio.go:339 | 卡片下载按钮 `window.location.href` |
| `/api/audioError` | GET | `path` | `{error: <缓存的播放错误文本或空>}` | serveApp:814 → `getAudioError` audio.go:105 | `recoverPlayerAudio` js:5630、js:5908 |
| `/api/fnmusic/cover` | GET | `coverId,size(默认160)` | 飞牛封面图片（max-age=300） | `fnmusicCoverHandler` fnmusic_handlers.go:528 | `fnCoverUrl` js:2647 |

### 2.5 扫描 / 统计 / 日志 / 权限

| 路径 | 方法 | 参数 | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/scan` | POST | — | `{started:true}`；已运行 `{started:true,already:true}`；失败 400 | serveApp:756 → `startLibraryScan` scan.go:504 | `doScan` js:5935 |
| `/api/scanStatus` | GET | — | `{running,stats,error,songs,files,total,current,phase,cancelling}` | `getScanStatus` scan.go:726 | js:5937、js:7453（轮询） |
| `/api/scanCancel` | POST | — | `{ok,cancelling}` | `scanCancelHandler` scan.go:492 | `cancelScan` js:5987 |
| `/api/stats` | GET | — | 统计汇总 `{total,withCover,missing*,totalSize,largeFiles(>50MB),shortDuration(<60s),formats,...}` | `statsHandler` stats.go:10 | `openStats` js:6016 |
| `/api/statsSongs` | GET | `missing,large,short,have,field,value,limit(1..1000,默认300),offset` | 明细行数组（statSong 结构） | `statsSongsHandler` stats.go:121 | `statLoadSongs` js:6185 |
| `/api/logs` | GET | `type(scan|app),tail(默认500)` | `{ok,dir,path,lines:[],latestScan}` | `logsHandler` applog.go:149 | `loadLogs` js:6253 |
| `/api/logs/download` | GET | `type` | 文本文件下载（`ServeContent`） | `logDownloadHandler` applog.go:178 | js:6243（href） |
| `/api/permissionProblems` | GET | — | 文件权限问题清单 | `permissionProblemsHandler` | `checkPerm` js:3352 |

### 2.6 设置 / 库根目录

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/settings` | GET/POST | GET 全量设置；POST `{providers:[],score_weights:{title,artist,cover,lyrics}}`（权重和>0 才保存） | `settingsResponse` | `settingsHandler` settings.go:507 | GET js:3071、POST js:3393 |
| `/api/audioSettings` | GET/POST | GET `{preview_bitrate,preview_bitrate_options,transcode_formats,transcode_format_options,duplicate_priority,duplicate_priority_options,duplicate_priority_labels}`；POST `{preview_bitrate:int,transcode_formats:[],duplicate_priority:string}` | `{ok,preview_bitrate,transcode_formats,duplicate_priority}` | `audioSettingsHandler` settings.go:543 | POST js:3432 |
| `/api/settings/history` | GET/POST | GET `{ok,history_retention_days,history_retention_options,history_retention_labels,operations_count,trash_files,trash_bytes}`；POST `{history_retention_days:int}` | 同上快照 | `historyRetentionHandler` settings.go:614 | POST js:3480 |
| `/api/library-root` | POST | `{path}` 或 `{paths:[]}`；必须绝对路径、位于 /volN 卷、目录存在可读 | `{ok,library_roots,previous_roots,scan_started,scan_busy,scan_warning}` | `setLibraryRootHandler` library_root.go:16 | `applyLibraryRoots` js:7433 |
| `/api/library-dir-options` | GET | — | `{ok,current_roots,options:[]}`（env `TRIM_DATA_ACCESSIBLE_PATHS` + 当前 Roots 去重） | `libraryDirOptionsHandler` library_root.go:190 | 设置页授权目录选择 |

### 2.7 删除 / 回收站 / 历史

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/delete` | POST | query `path` | 移入回收站；文件已不存在 `{ok:true,already_gone:true}`；越界 403 | `deleteSongHandler` delete.go:14 | js:4432、js:5147 |
| `/api/deleteBatch` | POST | JSON `{paths:[]}`（≤4MB） | `{ok,deleted:[],errors:[{path,error}]}` | `deleteBatchHandler` delete.go:127 | js:7282、js:7398 |
| `/api/deleteBatch/progress` | GET | — | `{running,done,total,processed,deleted,errors,finalizing,current?,started_at?,finished_at?}` | `deleteProgressHandler` delete.go:168 | js:7044（轮询） |
| `/api/trash` | GET | `page,size(1..500,默认50),q` | `{ok,entries:[trashEntry],page,size,matched_total,total_files,total_bytes,total_pages}`（mtime 降序） | `trashListHandler` trash.go:361 | `trashFetch` js:7704 |
| `/api/trash/restore` | POST | JSON `{paths:[]}` | `{ok,restored:[],errors:[]}` | `trashRestoreHandler` trash.go:426 | js:7774 区域（单条恢复）、js:7826/7870 区域 |
| `/api/trash/restoreAll` | POST | — | `{ok,restored:[],errors:[{path,error}]}` | `trashRestoreAllHandler` trash.go:487 | js:7744 |
| `/api/trash/empty` | POST | — | `{ok,removed:n,errors:[]}` | `trashEmptyHandler` trash.go:522 | js:7761 |
| `/api/history` | GET | `limit(1..200,默认50),offset` | `{operations:[Operation(Before/After.Cover 置 nil)],total,has_more}` | `historyHandler` history.go:71 | `loadHistory` js:7526 |
| `/api/undo` | POST | query `id,continue_error` | `{ok,operation}`；失败附 `undo_errors/failed_count`；已撤销 400；进行中 409 | `undoHandler` history.go:252 | `undoOp` js:7666 |
| `/api/undo/progress` | GET | — | `{running,done,total,processed,errors,finalizing,...}` | `undoProgressHandler` history.go:127 | js:7657（轮询） |
| `/api/history/clear` | POST | — | `{ok,deleted_operations:n}` | `historyClearHandler` history.go:447 | js:7508 |

### 2.8 整理 / 重复检测

| 路径 | 方法 | 参数/Body | 响应要点 | Handler | 前端调用点 |
|---|---|---|---|---|---|
| `/api/organize/preview` | GET/POST | query `template,limit` 或 body `{template}` | 整理计划（changes/conflicts 预览） | `organizePreviewHandler` organize.go:479 | js:6601 |
| `/api/organize/apply` | POST | JSON `{template}` | 执行结果（moved/errors/suffixed）；进行中 409 | `organizeApplyHandler` organize.go:593 | js:6637 |
| `/api/organize/progress` | GET | — | `{running,done,total,processed,conflicts_skipped,current,...}` | `organizeProgressHandler` organize.go:558 | js:6629（轮询） |
| `/api/duplicates` | GET | — | 重复概览+明细首屏（`priority` 来自设置 `duplicate_priority`；缓存空→400 提示先检测） | `duplicatesHandler` organize.go:885 | js:6902 |
| `/api/duplicates/detail` | GET | `page,page_size(≤200,默认50)` | `{ok,page,page_size,total,track_total,album_total,priority,groups:[]}` | `dupDetailHandler` organize.go:1241 | js:7000、js:7211 |
| `/api/duplicates/deleteAll` | POST | — | 推荐项批量删除（复用 deleteBatchCore）+ 重新 summarize；`{ok,deleted,errors,priority,track_total,album_total,summary}` | `dupDeleteAllHandler` organize.go:1283 | js:7070 |
| `/api/duplicates/progress` | GET | — | 检测进度快照 | `dupDetectProgressHandler` organize.go:878 | js:6890（轮询） |

### 2.9 飞牛（fnOS）集成

| 路径 | 方法 | 参数/Body | 响应要点 | Handler（fnmusic_handlers.go） | 前端调用点 |
|---|---|---|---|---|---|
| `/api/fnmusic/status` | GET | — | `FnMusicStatus`（configured/logged_in/url/username/server_name/error） | :32 | `loadFnMusicState` js:2693 |
| `/api/fnmusic/config` | GET/POST | GET 同上结构；POST `{url,username,password}`（登录成功才落盘；失败 200 `{ok:false,error,status}`） | `{ok:true,status}` 或错误 | :40 | GET js:3020、POST js:3040（配置弹窗）、js:3234（设置页） |
| `/api/fnmusic/favorites` | GET | `refresh=1|true` | `{configured,logged_in,items:[FnTrackInfo],byPath:{cleanPath→GUID}}`；未配置返回空壳 | :99 | js:2701 |
| `/api/fnmusic/favorites/add` | POST | `{path,trackGuid}`（trackGuid 空时后端按 path 解析） | `{ok:true,trackGuid,path,is_favorite}` | :134（on=true） | `toggleFnFavorite` js:2724 区域 |
| `/api/fnmusic/favorites/remove` | POST | `{trackGuid}` | 同上 | :134（on=false） | js:2617 |
| `/api/fnmusic/playlists` | GET | `refresh` | `{configured,playlists:[FnPlaylistInfo]}` | :186 | js:2763、js:2924 |
| `/api/fnmusic/playlists/create` | POST | `{name}` | `{ok:true}` | :210 | js:2759 |
| `/api/fnmusic/playlists/delete` | POST | `{guid}` | `{ok:true}` | :233 | js:2504 |
| `/api/fnmusic/playlists/tracks` | GET | `guid` | `{ok,playlist,tracks:[FnTrackInfo],total}` | :256 | js:2548 |
| `/api/fnmusic/playlists/tracks/add` | POST | `{guid,paths:[],trackGUIDs:[]}` | `{ok,added,unmatched}`；全部未匹配 404 | :282 | js:2743 |
| `/api/fnmusic/playlists/tracks/remove` | POST | `{guid,trackGUIDs:[]}` | `{ok,removed}` | :361 | js:2631 |
| `/api/fnmusic/playlists/export` | GET | `guid`（可选，空=全部） | `FnPlaylistBackup` JSON 下载（attachment） | :393 | js:2871、js:2881 |
| `/api/fnmusic/playlists/import` | POST | raw JSON（≤20MB） | `{ok,playlists_created,tracks_added,tracks_unmatched,errors}`；运行中 409 | :422 | js:2847 |
| `/api/fnmusic/favorites/export` | GET | — | `FnFavoritesBackup` 下载 | :460 | js:2915 |
| `/api/fnmusic/favorites/import` | POST | raw JSON | `{ok,added,skipped_already,unmatched,errors}`；409 | :478 | js:2892 |
| `/api/fnmusic/import/progress` | GET | `kind=playlists|favorites` | 导入进度快照 | :519 | `fnStartImportProgress` js:2812 区域 |

---

## 3. 前端全局状态清单（js() 内 `var`，行号为物理行）

### 3.1 基础与通用 UI
| 变量 | 行号 | 用途 | 生命周期 |
|---|---|---|---|
| `base` | 2052 | `window.location.pathname.replace(/\/$/,'')` —— API 前缀（支持任意挂载路径/反向代理） | 常量 |
| `gatewayAuthExpiredShown` | 2060 | 网关认证过期提示只弹一次 | 会话级 |
| `toastTimer` | 2100 | Toast 自动隐藏定时器 | 每次 showToast 重置 |
| `modalZTop` | 2112 | 弹窗 z-index 递增基址（90 起） | 单调递增 |
| `modalDragState` / `modalDragMargin` | 2172/2173 | 弹窗拖拽状态与边距钳制 | 拖拽期间 |
| `appDialogResolve` / `appDialogMode` / `appDialogChecked` | 2265/2266/2267 | appConfirm/appAlert 的 Promise 句柄与模式 | 弹窗开关期间 |
| `trimSDKPromise` | 7419 | 飞牛 SDK 加载 Promise（惰性单例 `getTrimSDK` js:7420） | 会话级 |
| `listScrollTick` | ~7885 | 滚动节流标志 | 瞬时 |
| `hostThemeBound` | ~7921 | 宿主主题已绑定标志 | 会话级 |

### 3.2 歌曲列表
| 变量 | 行号 | 用途 |
|---|---|---|
| `songCache` | 2053 | path→Song 映射缓存（卡片/弹窗复用，避免重复 `/api/song`） |
| `pageSize` | 2055 | 分页大小 200 |
| `loadedCount` / `totalCount` | 2056/2057 | 已加载条数 / 总数（X-Total-Count） |
| `listLoading` / `listSeq` | 2058/2059 | 加载锁 / 请求序号（丢弃陈旧响应） |
| `visiblePaths` | 4177 | 当前可见（已渲染）歌曲路径数组——删除前选择、批量打标范围都依赖它 |
| `selectedSongPath` / `cardElByPath` / `selectedCardEl` | 4038/4039/4040 | 当前选中歌曲及其 DOM 映射 |
| `candCache` | 2054 | 刮削候选缓存（单首简单模式） |

### 3.3 编辑弹窗
| 变量 | 行号 | 用途 |
|---|---|---|
| `currentEditData` | 4176 | 当前编辑歌曲的完整数据（song+tag+sources） |
| `editDraft` | 4175 | 未保存草稿（`saveEditDraft` js:4275） |
| `editScrape` / `editChosen` / `editCoverFromCandidate` | 4172/4173/4174 | 编辑弹窗内刮削上下文 / 已选候选索引 / 候选封面来源 |

### 3.4 播放器
| 变量 | 行号 | 用途 |
|---|---|---|
| `isPlayerMode` / `playerOpen` / `playerData` / `playerSeq` | 4178/4179/4180/4181 | 播放器模式标志 / 开关 / 歌曲数据 / 请求序号 |
| `playerLyrics` / `playerLyricActive` / `playerLyricManualScrollTs` / `playerLyricAutoScrolling` / `playerLyricAutoScrollTimer` | 4182–4186 | 歌词数组 / 当前行 / 手动滚动时间戳 / 自动滚动锁 / 定时器 |
| `PLAYER_LYRIC_MANUAL_SCROLL_MS` | 4187 | 15000 —— 手动滚动后暂停自动跟随的时长 |
| `playerSeeking` / `playerLoading` | 4188/4189 | seek 中 / 加载中标志 |
| `audioRecoveryAttempts` / `lastAudioTime` | 4190/4191 | 播放错误恢复尝试计数 / 最后播放时间（看门狗） |
| `playerTab` | 4192 | 'lyrics'|'tags' 视图 tab |
| `sharedAudio` | 4193 | **全局唯一 `<audio>` 元素引用**（playbar 与 player modal 共用同一音频源） |
| `playerMinimized` / `playQueue` / `playlistOpen` | 5205/5206/5207 | 最小化标志 / 播放队列 / 队列面板开关 |
| `currentAudioPath` | 5595 | 当前音频路径（audioError 轮询、恢复用） |
| `playerFromEdit` | 5049 | 是否从编辑弹窗进入（关闭时 `backToEdit`） |
| `playerScrapeSavedPath` | 5050 | 播放器内刮削保存后需要刷新的路径 |
| 歌词偏移（localStorage `ma_player_lyric_offsets_v1`） | 5480–5500 | `getStoredLyricOffsets/getStoredLyricOffset/saveStoredLyricOffset` —— **每首歌的歌词时间偏移，跨会话持久** |

### 3.5 刮削弹窗 / 批量任务
| 变量 | 行号 | 用途 |
|---|---|---|
| `scrapeModalContext/Path/Candidates/AllCandidates/Query/LyricsOnly/CoverOnly/Values/ReqSeq/JobId/JobRunning` | 4524–4534 | 刮削弹窗完整状态机（含增量轮询游标） |
| `candEditorCandidate` | 4567 | 候选二次编辑器当前候选 |
| `scrapeJobActive/scrapePollTimer/scrapePollToken/scrapePollRetries` | 6384–6387 | 批量增量刮削任务轮询状态 |

### 3.6 歌手侧栏 / 文件浏览 / 统计 / 日志
| 变量 | 行号 | 用途 |
|---|---|---|
| `artistSideOpen/Data/Loaded`、`selectedArtistKey` | 3558–3561 | 侧栏开关与数据 |
| `artistStatsPromise` / `artistRenderToken` | 3618/3659 | 统计请求单例 / 渲染令牌 |
| `folderSidebarOpen/folderCurrentPath/currentFolderFilter/folderNavStack/folderReqSeq/folderLoadPath/folderEntries/folderTotal/folderTotalDirs/folderTotalFiles/folderHasMore/folderLoadingMore/folderScrollPending/FOLDER_PAGE_SIZE` | 6651–6664 | 文件浏览侧栏完整状态（PAGE_SIZE=200） |
| `lastStatsData/statMetaDefs` | 5991/5992 | 统计快照与指标定义 |
| `statListFilter/statListPage/statListPageSize/statListTotal` | 6148–6151 | 统计明细列表分页（PAGE=100） |
| `currentLogType` | 6227 | 日志类型 'scan'|'app' |

### 3.7 重复检测 / 历史 / 回收站 / 飞牛
| 变量 | 行号 | 用途 |
|---|---|---|
| `dupViewMode/dupSummary/dupDetail/dupDetailPage/dupDetailPageSize/dupDetailLoadedPages/dupAutoLoading/dupTrackLegendRendered/dupAlbumLegendRendered/dupScrollHandler/dupDetecting/dupGen` | 6853–6864 | 重复检测视图状态机 |
| `dupDeletePollTimer/dupDeletePollSeq` | 7011/7012 | 重复删除进度轮询 |
| `dupTrackLegendHtml/dupAlbumLegendHtml` | 7097/7098 | 图例 HTML 常量 |
| `historyOps/historyFilter/historyQuery/historyTotal/historyHasMore` | 7468–7472 | 操作历史列表 |
| `trashQuery/trashLastData/trashPage/trashSize` | 7686–7689 | 回收站列表（SIZE=50） |
| `fnStatus/fnFavPaths/fnFavBusy/fnFavItems/fnPlaylistsCache` | 2347–2351 | 飞牛连接状态 / 收藏路径集 / 收藏操作锁 / 收藏条目 / 歌单缓存 |
| `fnSelKind/fnSelGuid/FN_PAGE_SIZE/fnFavPage/fnFavQuery/fnPlDetailGuid/fnPlDetailInfo/fnPlDetailTracks/fnPlDetailPage/fnPlDetailQuery/fnPlQuery/fnSectionDelegationDone` | 2353–2365 | 分栏选中项与分页/搜索状态（PAGE=50） |
| `fnPlaylistBtnEl/settingsBtnEl/trashBtnEl` | 3545/3547/3549 | 工具条按钮 DOM 缓存 |

---

## 4. CSS 架构（css()，web.go:1019–1906）

### 4.1 CSS 变量（主题令牌）
暗色主题定义于 `:root`（web.go:1021–1042），亮色主题整组覆盖于 `html[data-theme="light"]`（web.go:1043–1058）。变量清单（暗/亮值）：

| 变量 | 暗色 | 亮色 | 用途 |
|---|---|---|---|
| `--bg` | #17181f | #f4f6f9 | 页面背景 |
| `--bg-elev` | #20212b | #ffffff | 头部/抬起面板 |
| `--panel` | #242530 | #ffffff | 面板 |
| `--panel2` | #1f2029 | #f7f8fb | 面板变体 |
| `--panel3` | #2b2d3a | #eef2f7 | 面板变体 |
| `--panel-deep` | #15161d | #f0f3f7 | 深面板 |
| `--input` | #272936 | #ffffff | 输入框背景 |
| `--border` / `--border2` / `--border3` / `--border-soft` | rgba(255,255,255,.08/.11/.16/.055) | #e4e8ef/#e5e9f0/#d5dce8/#edf0f5 | 边框层级 |
| `--text` / `--text-strong` / `--text-soft` | #eef0f6/#f8f9fc/#c9cdd9 | #202632/#111827/#3d4758 | 文本层级 |
| `--muted` / `--muted2` / `--muted3` | #9a9fb0/#b3b8c8/#858a9d | #6b7385/#4d5669/#7b8496 | 弱化文本 |
| `--brand` | #eef2ff | #1f2937 | 品牌色 |
| `--accent` / `--accent-bg` / `--accent-border` | #7b8cff/#5b6ee8/#6f80f2 | #2f6fed/#2f6fed/#2a63d4 | 主强调色 |
| `--row-hi` / `--row-hi-strong` | rgba(123,140,255,.10/.20) | rgba(47,111,237,.07/.15) | 行高亮（选中态） |
| `--button` / `--button-hover` | #2a2c39/#343747 | #f5f7fb/#e9eef7 | 按钮 |
| `--edit-btn` / `--edit-btn-hover` / `--edit-border` | #2c3144/#363c53/rgba(255,255,255,.14) | #eff4ff/#dfe9ff/#d5e0f5 | 编辑按钮 |
| `--modal-bg` / `--modal-border` | #22232d/rgba(255,255,255,.12) | #ffffff/#e2e7ef | 弹窗 |
| `--overlay` / `--shadow` | rgba(7,9,16,.72)/rgba(0,0,0,.45) | rgba(15,23,42,.36)/rgba(15,23,42,.16) | 遮罩/阴影 |
| `--warn` / `--ok` / `--unknown` / `--placeholder` | #ffb3a7/#7de0b0/#ffb36b/#aab7d8 | #c2410c/#0f8a61/#b96a14/#8090ad | 语义色（缺失/完成/未知/占位） |
| `--cover-gradient` | linear-gradient(135deg,#2a3158,#332a57) | linear-gradient(135deg,#e8eefb,#efe9fb) | 封面占位渐变 |
| `--player-bg` / `--player-border` | #12131a/rgba(255,255,255,.1) | （未覆盖，沿用暗色） | 播放器 |
| `--scrollbar-thumb` / `--scrollbar-thumb-hover` | rgba(255,255,255,.20/.34) | rgba(17,24,39,.26/.42) | 滚动条 |

另有 `color-scheme:dark/light`（html 与 :root）与 `html.trim-host{background:transparent!important}`（飞牛宿主内嵌时透明）。

### 4.2 主题切换机制
1. `indexHtml`（web.go:~1016）head 内联脚本：按 `prefers-color-scheme` 预设 `document.documentElement.dataset.theme`（防首屏闪白）。
2. `applyTheme(theme)`（js:7922）：`document.documentElement.dataset.theme = t; style.colorScheme = t`。
3. `initHostTheme()`（js:7927）：飞牛 SDK 优先——`getPlatformConfig().theme` + `sdk.$on('os/theme', ...)`（`hostThemeBound` 锁定）；非宿主时回退 `matchMedia('(prefers-color-scheme: light)')` 监听（`applyFallback`/`watchFallback` js:7931/7933）。
4. Vue 迁移建议：保留 `data-theme` 属性切换 + CSS 变量方案（可直接复用 css() 的 `:root` / `html[data-theme="light"]` 两段），主题状态放 Pinia `themeStore`，宿主 SDK 适配层单独封装。

### 4.3 主要布局类名（按域分组，共 ~150 个顶层类）
- **骨架/头部**：`.app-layout` `.main-content` `.hdr` `.hdr-filters` `.hdr-folder-btn` `.hdr-artist-btn` `.search-wrap` `.toolbar` `.brand` `.input` `.input-clear-btn` `.status` `.pager` `.pb-sub` `.pb-title` `.hidden` `.warn` `.badge` `.toast` `.scroll-top-btn` `.sort-control` `.filter-control` `.custom-select`（`-trigger/-label/-menu/-option/-arrow/-divider`）
- **加载**：`.ma-loading` `.ma-loading-inline` `.ma-spinner`
- **卡片列表**：`.card` `.card-cover` `.card-info` `.card-foot` `.cover-reset-btn` `.cover-placeholder` `.cards` `.item` `.items` `.fmt-row` `.formrow`
- **歌手侧栏**：`.artist-sidebar` `.artist-side-head(-btns)` `.artist-side-search` `.artist-side-list` `.artist-side-count` `.artist-item` `.artist-item-main/-name/-meta` `.artist-avatar` `.artist-chip` `.artist-chip-name` `.artist-empty`
- **文件浏览侧栏**：`.folder-sidebar` `.folder-side-head` `.folder-head-actions` `.folder-back-btn` `.folder-backdrop` `.folder-breadcrumb` `.folder-crumb` `.folder-crumb-sep` `.folder-list` `.folder-row` `.folder-section-title` `.folder-file-actions` `.folder-empty` `.folder-load-hint`
- **弹窗系统**：`.modal` `.modal-box` `.modal-head` `.modal-body` `.modal-actions` `.app-dialog-modal` `.app-dialog-box` `.app-dialog-message` `.app-dialog-actions` `.app-dialog-checkrow` `.gateway-auth-body/-box/-icon`
- **编辑弹窗**：`.edit-layout` `.edit-left` `.edit-right` `.edit-bottom` `.edit-info(-copy/-k/-row/-v)` `.edit-path` `.edit-field` `.edit-field-area` `.edit-cover(-wrap/-input/-upload/-empty/-hint)` `.edit-reset-btn` `.fields`
- **刮削/候选**：`.scrape-modal` `.scrape-box` `.scrape-field(-grid)` `.scrape-results` `.scrape-hint` `.cand` `.cand-card` `.cand-edit-btn` `.cand-edit-cover(-url)` `.cand-edit-field` `.cand-edit-head-info` `.cand-edit-list` `.cand-edit-lyrics` `.cand-editor-box/-modal/-toolbar`
- **播放器**：`.player-modal` `.player-overlay` `.player-box` `.player-bg` `.player-content` `.player-view` `.player-topbar` `.player-left/-right` `.player-controls` `.play-btn` `.player-cover` `.player-title` `.player-sub` `.player-badge(-s)` `.player-line` `.player-times` `.player-volume` `.player-progress` `.player-tabs` `.player-tags` `.player-tag(.full)` `.player-lyric-area` `.player-lyrics` `.player-lyric-tools` `.player-lyric-offset-label` `.player-hint` `.player-error-text` `.player-loading` `.player-state-box` `.player-min-btn` `.playbar` `.playbar-actions` `.playbar-controls` `.playbar-cover` `.playbar-info` `.playbar-text` `.playlist-panel` `.playlist-head(-title)` `.playlist-list` `.playlist-row` `.playlist-empty`
- **飞牛分栏**：`.fn-manager(-body/-head/-tabs)` `.fn-split-body/-left/-list/-right(-body/-head/-headrow/-tools)` `.fn-split-item` `.fn-split-empty` `.fn-split-search` `.fn-tabs` `.fn-tab-count` `.fn-status-dot/-text` `.fn-head-actions` `.fn-left-actions/-search` `.fn-config-form/-note` `.fn-modal-head` `.fn-edit-actions` `.fn-detail-*`（cover/head/main/meta/title） `.fn-song-*`（row/head/title/album/meta/dur/fmt/cover/play-btn/actions/idx/list/main） `.fn-pl-*`（card/actions/top/main/name/meta/count/badge/cover/list/toolbar/tools/icon-btn/form/btn-view） `.fn-fav-btn` `.fn-icon-flip` `.fn-pager` `.fn-pick-card` `.fn-empty` `.fn-error`
- **扫描/统计**：`.scan-progress` `.scan-progress-track/-fill/-info` `.stats-grid` `.stat-card` `.stat-chart-panel/-dot/-line/-info/-title` `.stat-charts` `.stat-donut` `.stat-bar` `.stat-section-title` `.stat-missing-head/-list/-row` `.stat-list-head/-title` `.stat-pager` `.stat-song-row/-title/-main/-meta/-actions`
- **历史/回收站**：`.hist-*`（card/card-top/type/time/path/details/chips/toolbar/tabs/tab/search/id/source/state/summary/summary-card/move-line/undo-btn/empty） `.trash-pager` `.trash-sticky`
- **整理/重复**：`.dup-*`（toolbar/stats-grid/stat/stat-num/stat-cap/group/group-head/main/path/row/check-wrap/del-btn/field/fields/diff-badge(-s)/keep-badge/play-btn/album-row/album-text） `.bt-progresswrap/-fill/-progressbar`
- **设置**：`.settings-nav` `.settings-content` `.settings-section` `.settings-title` `.settings-grid` `.settings-hint` `.settings-check(-list)` `.set-lib-row`
- **日志**：`.logview`

迁移建议：css() 可**整段平移**为 Vue 工程的全局样式（如 `src/styles/main.css`），变量与类名不变；`.modal`/`.player-*` 等弹窗样式随组件拆分拆入各组件 `<style>` 或保留全局层。注意 css() 内联于 `<style>`（无外部文件），迁移时需拆为独立 CSS 并由 Vite 处理。

---

## 5. 图标系统（icons.css）

### 5.1 实现机制

`internal/app/assets/icons.css`（42 行超长行文件）**不是字体文件**，而是基于 CSS `mask` 的 SVG 图标集：

```css
.iconfont{display:inline-block;width:1em;height:1em;background-color:currentColor;
  mask-image:var(--ma-icon);mask-size:contain;mask-repeat:no-repeat;...}
.iconfont.ri-xxx-line{--ma-icon:url("data:image/svg+xml;base64,...")}
```

- 图标来源：**Lucide Icons** 子集（ISC License，`internal/app/assets/Lucide-LICENSE.txt`）。
- 颜色由 `background-color:currentColor` 继承（图标颜色 = 文字颜色，主题切换自动生效）。
- 注入点：`internal/app/web.go:1904` —— `css()` 函数末尾拼接 `` ` + iconFontCSS() ``；`internal/app/iconfont.go:9` `//go:embed assets/icons.css`，`:11` `func iconFontCSS() string`。
- 使用方式：`<i class="iconfont ri-play-fill"></i>`（js() 中所有图标均为内联 `<i>` 标签拼接）。

### 5.2 图标类名清单（34 个）

| 类名 | 用途（在前端的典型位置） |
|---|---|
| `ri-folder-settings-line` | 文件夹侧栏开关 |
| `ri-arrow-up-line` | 回到顶部 |
| `ri-play-fill` / `ri-pause-fill` | 播放/暂停（卡片、播放条、播放器弹窗） |
| `ri-skip-back-fill` / `ri-skip-forward-fill` | 上一首/下一首 |
| `ri-heart-fill` / `ri-heart-line` | 收藏（实心=已收藏；heart-line 为动态拼接 js:2673/3934） |
| `ri-play-list-add-line` | 添加到歌单 |
| `ri-music-2-fill` | 曲库列表区标识 |
| `ri-edit-line` | 编辑 |
| `ri-eye-line` | 试听 |
| `ri-download-2-line` | 下载 |
| `ri-image-line` | 封面（icons.css 已定义，但 web.go 中未见引用——预留） |
| `ri-magic-line` | 自动刮削（批量打标） |
| `ri-price-tag-3-line` | 整理/标签 |
| `ri-bar-chart-box-line` | 统计 |
| `ri-delete-bin-line` | 回收站 |
| `ri-history-line` | 操作历史 |
| `ri-settings-3-line` | 设置 |
| `ri-save-line` | 保存 |
| `ri-refresh-line` | 刷新/重新扫描 |
| `ri-rotate-ccw-line` | 撤销 |
| `ri-replay-10-line` / `ri-forward-10-line` | 歌词偏移 -10s / +10s |
| `ri-upload-2-line` | 封面上传 |
| `ri-check-line` | 应用候选 |
| `ri-close-line` | 关闭 |
| `ri-file-text-line` | 歌词/文本 |
| `ri-file-copy-2-line` | 复制 |
| `ri-arrow-down-line` / `ri-arrow-left-line` | 面包屑/后退 |
| `ri-shield-check-line` | 权限检查 |
| `ri-volume-up-line` | 音频输出 |

> 注：icons.css 共 34 个图标；其中 32 个以 `class="iconfont ri-*"` 静态使用，`ri-heart-line` 为动态拼接使用，`ri-image-line` 预留未用。另有几处图标在 body() 中是**内联 SVG**（硬编码 path，不走 iconfont）：搜索框放大镜（`.search-icon svg`，web.go:1061–1062）、歌手按钮头像（#artistBtn，web.go:1926）、排序/筛选图标、回到顶部箭头。Vue 迁移时可将 icons.css 转为全局 CSS 或改用组件化图标方案（保持 `mask` + `currentColor` 机制即可无痛迁移）。

### 5.3 尺寸覆盖规则（css() 内）

```css
button .iconfont{font-size:15px}
.player-controls button .iconfont{font-size:18px}
.player-controls button.play-btn .iconfont{font-size:32px}
.card-foot .edit-btn .iconfont,.card-foot .download-btn .iconfont,.card-foot .play-btn .iconfont{font-size:12px}
.card-cover .cover-placeholder .iconfont{font-size:44px}
.player-cover .iconfont{font-size:64px}
```

### 5.4 trim-web-app.js（宿主 SDK）

- `internal/app/assets/trim-web-app.js`：52128 字节，`@trimjs/web-app 0.7.0`（MIT）。
- 经 `internal/app/trim_sdk.go` `//go:embed` → 路由 `/trim-web-app.js`（Cache-Control 86400）。
- 前端 `getTrimSDK()`（js:7420）惰性加载，单例缓存 `trimSDKPromise`（js:7419）。
- 提供：`getPlatformConfig()`（含 `theme`）、`$on('os/theme')` 事件订阅、`TRIM_DATA_ACCESSIBLE_PATHS`（库目录选择器可用路径）、`isWeb/isStandaloneWeb` 判定。
- **迁移注意**：Vue 工程构建产物不含此 SDK，它由飞牛（fnOS）宿主页面注入。Vue 版若仍需宿主集成，须保留该脚本加载逻辑（或降级为普通浏览器模式）。

---

## 6. Vue 3 组件边界建议

### 6.1 总体判断

- **不需要 vue-router**：当前是「单页 + 弹窗」模式，所有视图（曲库/歌手/文件夹）都在同一页面上切换，弹窗全部由 `openModal()`（js:2119）统一管理。设置页内的导航标签（`setActiveNavTab`，js:3156）只是弹窗内的 tab 切换，无需路由。
- **需要 Pinia**：全局状态量极大（~60 个全局变量，见第 3 章），跨组件共享明显（歌曲缓存、播放器、弹窗栈、主题）。建议按领域拆 store。

### 6.2 建议的 Pinia store（10 个）

| Store | 收纳的全局变量（js 行号） | 说明 |
|---|---|---|
| `useSongsStore` | `songCache`(2053) `loadedCount`(2056) `totalCount`(2057) `listLoading`(2058) `listSeq`(2059) `pageSize`(2055) `selectedSongPath`(4038) `cardElByPath`(4039) `selectedCardEl`(4040) `visiblePaths`(4177) `sortState`(3756) | 列表分页/选择/缓存；`loadSongsPage`(3962) 迁为 action |
| `usePlayerStore` | `playerOpen`(4179) `playerData`(4180) `playerSeq`(4181) `playerLyrics`(4182) `playerLyricActive`(4183) `playerTab`(4192) `sharedAudio`(4193) `currentAudioPath`(5595) `playQueue`(5206) `playlistOpen`(5207) `playerMinimized`(5205) `playerLoading`(4189) `playerSeeking`(4188) `audioRecoveryAttempts`(4190) `lastAudioTime`(4191) `playerFromEdit`(5049) `playerScrapeSavedPath`(5050) | 播放器状态机（含歌词高亮/偏移/错误恢复） |
| `useEditStore` | `editDraft`(4175) `currentEditData`(4176) `editScrape`(4172) `editChosen`(4173) `editCoverFromCandidate`(4174) | 编辑弹窗草稿 |
| `useScrapeStore` | `scrapeModal*`(4524–4534) `candEditorCandidate`(4567) `scrapeJobActive`(6384) `scrapePollTimer`(6385) `scrapePollToken`(6386) `scrapePollRetries`(6387) | 刮削弹窗 + 批量打标 job 轮询 |
| `useFnMusicStore` | `fnStatus`(2347) `fnFavPaths`(2348) `fnFavItems`(2350) `fnPlaylistsCache`(2351) `fnSelKind`(2353) `fnSelGuid`(2354) `fnFavPage/fnFavQuery/fnPlDetail*`(2357–2364) `fnPlQuery`(2364) | 飞牛收藏/歌单面板 |
| `useLibraryStore` | `folderSidebarOpen`(6651) `folderCurrentPath`(6652) `currentFolderFilter`(6653) `folderNavStack`(6654) `folderReqSeq`(6655) `folderEntries`(6657) `folderTotal*`(6658–6660) `folderHasMore`(6661) `FOLDER_PAGE_SIZE`(6664) | 文件夹侧栏 |
| `useArtistStore` | `artistSideOpen`(3558) `artistSideData`(3559) `artistSideLoaded`(3560) `selectedArtistKey`(3561) `artistStatsPromise`(3618) `artistRenderToken`(3659) | 歌手侧栏 |
| `useStatsStore` | `lastStatsData`(5991) `statMetaDefs`(5992) `statListFilter/Page/PageSize/Total`(6148–6151) | 统计弹窗 |
| `useToolsStore` | `dupViewMode`(6853) `dupSummary`(6854) `dupDetail`(6855) `dupDetailPage/PageSize`(6856–6857) `dupDetecting`(6863) `dupGen`(6864) `dupDeletePoll*`(7011–7012) `orgPresets`(6535) `orgSample`(6545) `currentLogType`(6227) `btFieldDefs`(6260) | 整理/重复/日志/批量打标 |
| `useHistoryTrashStore` | `historyOps`(7468) `historyFilter/Query/Total/HasMore`(7469–7472) `trashQuery`(7686) `trashLastData`(7687) `trashPage/Size`(7688–7689) | 历史撤销 + 回收站 |

另有轻量 store：`useThemeStore`（主题，见 6.3）、`useScanStore`（`scanProgressPhase`(5957)）、`useSettingsStore`（设置表单态）。

### 6.3 组件拆分建议

**布局层**
- `AppLayout.vue`（对应 `.app-layout`）：根容器，持有 `folderSidebarOpen`/`artistSideOpen` 的 UI 开关。
- `FolderSidebar.vue` + `ArtistSidebar.vue` + `FolderBackdrop.vue`。
- `AppHeader.vue`（`.hdr`）：搜索框、歌手/文件夹按钮、排序/筛选 custom-select、歌手 chip。
- `AppToolbar.vue`（`.toolbar`）：scan/batch/organize/tools/stats/trash/settings 按钮 + 扫描进度条 + status。

**列表层**
- `SongCardList.vue`（`#cards`）+ `SongCard.vue`（卡片：封面/标题/歌手/标签行 + 播放/收藏/编辑/下载脚按钮）。
- `PagerInfo.vue`（`#pager` 状态文本）。
- 无限滚动逻辑（`maybeAutoLoadMore` js:3953）收敛进 `useSongsStore` action。

**弹窗层（每个弹窗一个组件，统一 ModalShell 包裹）**
- `ModalShell.vue`：封装 `openModal/closeModal`（js:2119/2137）+ 拖拽（`modalDragState` js:2174）+ 层叠（`modalZTop` js:2112）+ ESC/遮罩关闭。
- `PlayerModal.vue`（`#playerModal`）：内含 `PlayerCover.vue`、`LyricsPane.vue`（歌词高亮/偏移 ±10s）、`TagPane.vue`（标签编辑）、`ScrapePane.vue`（刮削入口）、播放控制条。
- `EditModal.vue`（通用 `#modal` 复用）：`EditForm.vue` + `ScrapeModal.vue` + `CandEditorModal.vue`（候选编辑器）。
- `StatsModal.vue`、`LogsModal.vue`、`HistoryModal.vue`（含 `UndoBar.vue`）、`TrashModal.vue`、`ToolsModal.vue`（整理/重复两个 tab）、`BatchTagModal.vue`、`SettingsModal.vue`（内部 5 个 section + 导航 tab）、`FnMusicModal.vue`（收藏/歌单 split 视图 + `FnConfigModal.vue` + `FnPlaylistPicker.vue`）。
- `AppDialog.vue`：确认/警告弹窗（`appConfirm` js:2321 / `appAlert` js:2325 的 Promise 化 API 保留）。
- `ToastHost.vue`（`#toast`，`showToast` js:2101 迁为 composable）。

**通用组件**
- `CustomSelect.vue`（替代 `initCustomSelect` js:3806 / `positionCustomMenu` js:3781 / `closeAllCustomSelects` js:3769）。
- `IconFont.vue` 或直接全局 CSS 引入 icons.css。
- `Playbar.vue`（`#playbar` 迷你播放条）+ `PlaylistPanel.vue`（`#playlistPanel`）。

**composable（非组件状态）**
- `useApi.js`：封装 `api()`（js:2078，base 计算 + JSON 解析 + 401/网关过期处理）。
- `usePoll.js`：统一轮询（scanStatus/candidatesJob/scrapeJob/progress 类），带 `reqSeq` 防竞态。
- `useModalStack.js`、`useTheme.js`（`applyTheme` js:7922 / `initHostTheme` js:7927）。

### 6.4 状态归属速查

| 状态 | 归属 |
|---|---|
| 歌曲列表/缓存/选择 | `useSongsStore` |
| 播放器（含 sharedAudio DOM 引用） | `usePlayerStore`（audio 元素建议用 provide/inject 或 store 内 `markRaw` 持有） |
| 编辑草稿 | `useEditStore` |
| 弹窗开关 | 各弹窗 store 的 `open` 字段 + `ModalShell` 受控 |
| 主题 | `useThemeStore`（读 trim SDK 事件 + matchMedia 回退） |
| toast/dialog | 全局 composable（`showToast`/`appConfirm`） |

---

## 7. 迁移风险点

按风险从高到低排列：

### 7.1 base URL 计算（高）
`js:2052`：`var base = window.location.pathname.replace(/\/$/, '')`。
- 应用可挂载在任意路径（如 `/musicassistant/`），所有 API 调用都是 `base + '/api/...'`。
- **Vite 迁移**：dev server 需配置 `server.proxy`（把 `/api` 代理到 Go 后端）或构建时用 `import.meta.env.BASE_URL`；生产产物仍由 Go 服务，`base` 逻辑可保留（用 `window.location.pathname` 计算）或改为 `import.meta.env.BASE_URL`。

### 7.2 内置转码（go-astiav）+ 音频流（高）
- `/api/audio`（audio.go:395 `audioStreamHandler`）：非可直放格式（如 FLAC 部分场景）经内置 go-astiav 转码为 OGG/Opus（无外部 ffmpeg CLI 回退）；转码需等待最多 8s 拿到 `Content-Length` 才能拖动进度条（前端 `playerLoading`/`audioRecoveryAttempts` js:4189/4190 配合）。
- `/api/audioError`（js:5630/5908 轮询）：播放器报错时查询后端错误原因。
- `/api/download` 与 `/api/audio` 均经 `http.ServeContent` 支持 **HTTP Range**——Vue 的 `<audio>` 元素天然支持，无需改动，但 dev proxy 需透传 Range 头。

### 7.3 sharedAudio 全局单例（高）
`js:4193`：全应用只有一个 `<audio id="sharedAudio">`，播放器弹窗与迷你播放条共用。Vue 迁移须保持单例（组件内 `ref` + `markRaw`，或 store 持有），避免多实例导致播放冲突。

### 7.4 轮询与竞态令牌（高）
9 处轮询（见第 3 章），每处都有防竞态令牌：
- 列表：`listSeq`（js:2059）
- 文件夹：`folderReqSeq`（js:6655）
- 歌手：`artistRenderToken`（js:3659）
- 刮削弹窗：`scrapeModalReqSeq`（js:4532）
- 批量打标 job：`scrapePollToken`（js:6386）+ `scrapePollRetries`（js:6387，失败重试计数）
- 播放器：`playerSeq`（js:4181）
- 重复检测：`dupGen`（js:6864）、`dupDeletePollSeq`（js:7012）
Vue 迁移建议统一为 `usePoll` composable + `AbortController`，保留「响应带旧 seq 则丢弃」语义。

### 7.5 字符串拼 HTML（高）
js() 所有渲染函数用 `` `...${esc(x)}...` `` 拼 HTML（`esc()` js:2108 做 HTML 转义）。Vue 模板天然转义，但需逐一核对原拼接中的**条件类名/内联样式**（如候选高亮 `.cand-active`、diff 徽章），避免样式回归。

### 7.6 弹窗拖拽 + 层叠（中）
`openModal`（js:2119）支持拖拽移动（`modalDragState` js:2174、`clampModalDrag` js:2180、`applyModalDrag` js:2205）+ `modalZTop`（js:2112）层叠管理 + `raiseModalOverlay`（js:2113）。Vue 迁移若用 `Teleport`/组件化弹窗，需保留拖拽手柄与 z-index 递增逻辑，否则多弹窗（编辑+刮削+候选编辑器同时开）会错乱。

### 7.7 Promise 化确认弹窗（中）
`appConfirm`（js:2321）/`appAlert`（js:2325）返回 Promise，`appDialogResolve`（js:2265）单槽。删除确认、撤销确认都依赖它。Vue 迁移建议保留 composable `useDialog()`，勿改成命令式 DOM。

### 7.8 自定义下拉（中）
`initCustomSelect`（js:3806）+ `positionCustomMenu`（js:3781，菜单定位需考虑视口边界）+ `closeAllCustomSelects`（js:3769）。排序/筛选/歌手选择都用它。Vue 可用原生 `<select>` 或组件化，但注意**筛选联动**：`currentListFilterState`（js:6298）/`appendCurrentListFilterParams`（js:6327）把筛选状态拼进批量打标/刮削的查询参数。

### 7.9 无限滚动三套实现（中）
- 列表：`maybeAutoLoadMore`（js:3953）
- 文件夹：`folderMaybeLoadMore`（js:6812）/`folderLoadMorePage`（js:6817）
- 重复详情：`dupLoadMoreDetail`（js:7201）+ `dupScrollHandler`（js:6862，滚动监听需正确绑定/解绑）
三套逻辑相似但参数不同（`FOLDER_PAGE_SIZE`=200，`pageSize`=200，dup 分页另有 `dupDetailPageSize`），迁移时抽公共 `useInfiniteScroll`。

### 7.10 localStorage 使用（中）
仅一处：`ma_player_lyric_offsets_v1`（js:5482 读 / js:5497 写 / js:5500，`getStoredLyricOffsets` js:5480 / `saveStoredLyricOffset` js:5494）——按歌曲 path 存歌词偏移秒数。Vue 迁移保持 key 不变（用户已保存的偏移不丢失），封装进 `usePlayerStore`。

### 7.11 主题切换（中）
4 步机制（见 4.2）：内联脚本设 `data-theme` → `applyTheme`(js:7922) 同步 `colorScheme` → `initHostTheme`(js:7927) 订阅 trim SDK `os/theme` 事件 → `matchMedia` 回退监听。Vue 迁移需保留「宿主主题优先、系统主题回退」语义，且 `html.trim-host` 背景透明规则要带上。

### 7.12 网关认证过期（中）
`showGatewayAuthExpired`（js:2061）/`reloadAfterGatewayAuthExpired`（js:2069）：iframe 场景下检测 `window.top.location.origin`（js:2071 区域），过期时提示并刷新。飞牛嵌套部署特有逻辑，Vue 版若脱离 iframe 可降级，但需保留判定。

### 7.13 移动端布局（低）
`isMobileLayout()`（js:3562，`window.innerWidth <= 900`）控制侧栏/弹窗行为。Vue 用 CSS 媒体查询替代大部分，但 JS 驱动的侧栏开关仍需保留。

### 7.14 sticky 工具栏同步（低）
`syncToolbarStickyTop`（js:7908）：`.toolbar` 的 sticky top 跟随 `.hdr` 高度（resize 监听重算）。Vue 迁移可用纯 CSS（`position:sticky` + 计算 top）或保留监听。

### 7.15 其他易漏点（低）
- `/api/songs` 的 **`X-Total-Count` 响应头**（非 JSON body）——`loadSongsPage`(js:3962) 依赖它取总数；dev proxy 需透传该头。
- `/api/song` 索引未命中时回退**回收站试听**（`trashPreviewSong`）——前端无感知，后端行为，迁移不用改。
- `/api/edit` 的 `noop:true`（无变更）与 FLAC 顺序修复特例（web.go:8561）——前端 `saveEditedSong`(js:4452) 需识别。
- 歌词时间戳解析/平移：`parseLyricsForView`(js:4214)、`shiftLyricsTimestamps`(js:4241)、`fmtAudioTime`(js:4263)——纯逻辑，可直接抽为 util 测试。
- `updateScanProgress`(js:5964)/`resetScanProgress`(js:5958)/`cancelScan`(js:5985)：扫描进度条 DOM 由 JS 动态创建/更新，Vue 迁移改为响应式进度条组件。

---

## 附：迁移工作量粗估

| 模块 | 原生 JS 行数（约） | Vue 迁移难度 |
|---|---|---|
| js() 总计 | ~5900（2050–7963） | — |
| 列表/卡片/分页 | ~700 | 中 |
| 播放器弹窗 | ~1100（3011–5868 区域） | 高（音频状态机） |
| 编辑/刮削/候选 | ~900 | 高 |
| 批量打标 job | ~300 | 中 |
| 整理/重复检测 | ~700 | 中 |
| 设置/库根/音频设置 | ~400 | 低 |
| 历史/回收站 | ~400 | 低 |
| 飞牛集成（fnmusic） | ~600 | 中 |
| 弹窗框架/拖拽/dialog/toast | ~300 | 中 |
| CSS | ~890（1019–1906） | 低（整段平移） |

> 建议迁移顺序：先搭 Vite 工程 + 全局 CSS/icons + ModalShell/dialog/toast 基建 → 列表/卡片 → 播放器 → 编辑/刮削 → 工具类弹窗 → 飞牛集成（可选，依赖宿主 SDK）。
