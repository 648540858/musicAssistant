# 交付报告：编辑弹窗 + 刮削域移植（原生 JS → Vue 3）

验证状态：`cd web && npx vite build` ✅ 通过（1.03s）；两个组件另经临时入口
`__check/` 真实打包验证（30 modules transformed，临时文件已清理）；
stores 经 `node --input-type=module` 导入验证（解析通过；`window is not defined`
来自 `src/api/client.js:4` 的 `window.location`，Node 环境预期行为，浏览器无影响）。
未触碰禁改文件（App.vue/AppToolbar.vue/SongCard*.vue/其他域 store 均未改动）。

---

## 一、文件清单与内容概述（4 个新增文件）

### 1. `web/src/stores/edit.js`（521 行）— `useEditStore`
编辑弹窗全部状态机与动作，照抄 js:4172-4176 状态语义 + renderEditModal/openEditModal/
saveEditedSong/selectEditCandidate/scrapeIntoEdit/backToEdit/saveEditDraft/uploadCover。

- **模块级导出**：`EDIT_NAMES`（8 字段名）、`SCRAPE_FIELDS`（6 搜索字段）、
  `EDIT_FIELD_ROWS`（表单行 [key,label]，供模板 v-for）。
- **状态**（照抄语义）：`open/view('edit'|'picker')/path/song/tag/sources/loading/
  lyricsLoadError/fields(reactive 8 字段)/editScrape/editChosen/editCoverFromCandidate/
  editDraft/coverBust/coverInputKey/coverUploading/saveBusy/saveHint/scrapeHint/
  pickerLoading/pickerError/pickerPath/pickerName/pickerCreating/pickerPlaylists/
  coverPreviewUrl/coverImgSrc/lyricsLabel/lyricsPlaceholder/favActive/infoRows`。
  `editDraft` 为**内存 ref**（照抄 js:4175 `var editDraft = null`，非 localStorage）。
- **动作**：`openEdit(path)`（拉 `/api/song` 详情+标签，恢复草稿字段，关闭守卫
  `!open||path!==p 则丢弃`照抄）、`saveDraft`、`fieldBaseline`（基线对比）、
  `resetField(key)`（照抄 resetEditField js:4384-4408）、`uploadCover(file)`
  （POST /api/cover/upload，≤12MB，成功后 coverBust++ 重挂 img）、`saveEdit`
  （照抄 saveEditedSong js:4452-4493：仅非空字段 append + `overwrite=all` +
  候选 coverProvider/coverId/coverUrl；noop/成功/失败三态 hint）、
  `selectEditCandidate(idx)`、`applyCandidateFieldsToEdit(fields)`（候选二次编辑器
  覆盖表单）、`scrapeIntoEdit()`（照抄 js:4517-4534：saveDraft→收集表单值→
  `scrapeStore.openScrapeResults(p,'edit',vals)`）、`playPreview`（saveDraft+
  openPlayer(fromEdit)）、`backToEdit`、`refreshAfterPlayerScrape(path)`、
  `deleteSong`（POST /api/delete）、`fnToggleFavorite`、
  `openPlaylistPicker/closePicker/pickerCreateAndAdd/pickerAddTo`（照抄
  openFnPlaylistPicker js:3496-3545）、**跨域钩子** `isEditOpenFor/readEditFormTag/
  getCoverCandidate/closeEdit/copyPath`。

### 2. `web/src/stores/scrape.js`（444 行）— `useScrapeStore`
单首刮削弹窗状态机（edit/player 双上下文共用），照抄 js:4524-4534 状态 +
openScrapeResults/fetchScrapeCandidates/pollJob/closeScrapeModal/stopScrapeCandidates/
selectScrapeCandidate/candEditor 全套。

- **模块级导出**：`SCRAPE_FIELD_DEFS`（6 字段 [key,label]）、`CAND_EDITOR_FIELDS`
  （title/artist/album/year/track/disc/cover/lyrics）、`coverPreviewUrl(c)`
  （拼 `/api/coverPreview?provider=&id=&cover_url=`，照抄 js:4507）。
- **状态**：`open/title/context/path/allCandidates/query/lyricsOnly/coverOnly/
  values(reactive 6 字段)/reqSeq/jobId/jobRunning`（照抄 js:4524-4534）+
  UI 派生 `candidates`（去重键 provider+id+title+artist、score 降序→有封面优先、
  lyricsOnly/coverOnly 过滤）/`listHidden/placeholderText/buttonLabel/runDisabled/
  runBusy/stopHidden/fieldHint/listError/listStarted/listPhase/loadingText/
  placeholderMsg/infoText` + 候选编辑器 `candEditorOpen/candEditorCandidate/
  candPickAll/candPicks/candEditorHeadInfo/candEditorApplyLabel`。
- **reqSeq 过期丢弃**：`fetchScrapeCandidates` 入口 `seq=++reqSeq`，每次 poll
  回调先 `if (reqSeq.value !== seq) return`（照抄原闭包 seq 语义，显式传参
  `pollJob(expectedSeq, after, failures)`）。
- **轮询**：start 无 id → throw '刮削任务启动失败'；status `seq!==undefined→
  after=seq`；`running||!done` → 350ms 续轮；完成态 canceled→hint '刮削已停止'、
  `error&&无候选`→warn '刮削失败: '+error；网络 catch failures++>5 终止否则 800ms
  重试。`closeScrapeModal/stopScrapeCandidates` 均 `reqSeq++` + cancel 旧 job
  （`.catch(()=>{})`）。
- **动作**：`openScrapeResults(path, context, formValues, opts)`（sameSession 判定
  照抄 js:4822；edit 上下文自动开始刮削，player 等用户点击；四种标题）、
  `fetchScrapeCandidates/stopScrapeCandidates/selectScrapeCandidate`（edit→
  `editStore.editScrape=candidates.slice()+editChosen=idx+closeScrapeModal+
  selectEditCandidate(idx,true)`；player→按 lyricsOnly/coverOnly 应用歌词/封面）、
  `openCandEditor/closeCandEditor/confirmCandEditor/onPickAllChange/onPickChange/
  candHas(key)`（cover→cover_url、lyrics→lyrics、其余直取；无勾选 toast
  '请至少勾选一个字段'；edit→applyCandidateFieldsToEdit、player→
  applyCandidateFieldsToPlayer+setStatus('已按勾选字段载入候选，点击保存写入')）。

### 3. `web/src/components/EditModal.vue`（124 行）
照抄 renderEditModal（js:4302-4368）DOM：`edit-layout`（左：`edit-cover-wrap/
ed_coverBox/ed_coverFile/cover-reset-btn/edit-cover-hint/edit-info` 信息行+路径
复制按钮；右：`fn-edit-actions` 刮削补充/播放/收藏到飞牛/加入飞牛歌单+scrapeHint、
`EDIT_FIELD_ROWS` v-for 字段行+reset 按钮、lyrics textarea、coverUrl、
`edit-bottom` 删除文件/saveEditHint/取消/保存）+ **歌单选择视图**（view==='picker'，
照抄 openFnPlaylistPicker：新建歌单表单+`fn-pick-card` 列表）。
- 封面 `<input :key="editStore.coverInputKey">` 重挂替代原 `input.value=''`。
- 歌单视图做组件内视图切换（原码复用同一 #modal），ModalShell `:title` 动态。
- `fn-pick-add` 按钮无自身 handler（冒泡到卡片 @click，照抄原码）。

### 4. `web/src/components/ScrapeModal.vue`（124 行）
照抄 openScrapeResults/renderScrapeModalScaffold/renderScrapeModalCandidates/
renderCandEditor（js:4535-4888）DOM：`edit-path` 完整路径、6 字段
`scrape-field-grid`（`input-clear-wrap/input-clear-btn(.visible)` 清空+聚焦）、
player 上下文 `fields` 歌词/封面过滤复选（互斥 @change）、`modal-actions` 刮削
（ma-spinner+刮削中...）/停止/fieldHint、`scrape-results` 候选卡片（thumb/ct/ca/cl
有歌词·provider_label/cand-edit-btn）、**第二个 ModalShell** 候选二次编辑器
（candEditorModal：全选可用字段、cand-edit-field 列表 cover 缩略图+url/lyrics pre/
其余文案「（无）」、确认覆盖表单|确认应用到播放/取消）。
- 原码 `img.onerror` 回退图标 → `thumbFailed` reactive 映射（键 provider|id|title）。
- 原码命令式 DOM 列表 → `candidates` 计算属性 + `listPhase` 状态分支渲染。

### 弹窗切换语义（任务第 5 点）
原码编辑弹窗与刮削弹窗是**两个独立 modal**（#modal 与 #scrapeModal/#candEditorModal），
非同一 modal 内切换 → 交付为三个组件：EditModal、ScrapeModal（刮削）、ScrapeModal 内
第二个 ModalShell（候选编辑器，照抄原码 candEditorModal 独立弹窗语义）。

---

## 二、实测 API 契约表（后端 127.0.0.1:18080，测试曲 /tmp/ma-test-music/歌手A/sample1.mp3）

| 接口 | 请求 | 实测响应形状 |
|---|---|---|
| `GET /api/song?path=<enc>` | path 需 URL 编码 | `{ok:true, preview_bitrate, preview_transcoded, song:{album,artist,disc,duration,format,hasCover,hasLyrics,mtime,path,sampleRate,scrapeStatus,size,sources,title,track,unknownArtist,updated,year}, sources:{}, tag:{album,artist,cover,coverMime,disc,lyrics,title,track,year}}` |
| `POST /api/edit` | form-urlencoded（也接受 JSON≤4MB）；字段 path/title/artist/album/year/track/disc/lyrics/overwrite/coverUrl/coverProvider/coverId；仅非空字段生效，overwrite=all 全替换 | 成功 `{ok:true, path, operation_id:N, updated_fields:["year",...], song:{...songToMap}}`；实测 `year=2025&overwrite=all` → `{"ok":true,"operation_id":3,...,"updated_fields":["year"]}`；无变更 `{ok:true, noop:true, path}`；错误 404 "song not found" / 500 "读取标签失败:..." / 502 "cover fetch:..." |
| `POST /api/cover/upload?path=<enc>` | multipart，字段名 **`file`**，≤12MB，仅 JPG/PNG/GIF/WEBP/BMP | 成功 `{ok:true, operation_id:N, song:{...hasCover:true...}, updated_fields:[...]}`（实测 1×1 PNG → ok，hasCover:true）；错误 400（缺 file/空/超 12MB/格式不支持/仅支持...）、404、405 |
| `GET /api/cover?path=<enc>&t=<ts>` | t 为缓存破坏时间戳 | 有封面 200 image；无封面 404 `text/plain "no cover"`（实测 404，当时 hasCover:false） |
| `GET /api/coverPreview?provider=&id=&cover_url=` | 参数名 **`cover_url`**（coverPreviewHandler cover.go:283，带 provider\|id\|url 缓存 + Cache-Control max-age=3600） | 200 image/jpeg（实测 54651B）；404 "no cover url"/"unknown provider"/"cover fetch failed"。注意：`candidateCoverGetHandler`（cover.go:233）用 `url` 参数，是**另一条路由**，勿混用 |
| `GET /api/metadata/candidatesJob/start?params` | `path=&limit=10&lyrics=1&use_form=1&title=&artist=&album=&year=&track=&disc=`（原码 6 字段恒发，空值也发） | `{id:"cj-1798107103819726572-1", limit:10, query:"sample1"}`；**id 必填**否则前端 throw '刮削任务启动失败' |
| `GET /api/metadata/candidatesJob/status?id=&after=N` | after=上次 seq（增量游标） | `{canceled, candidates:[...], done, id, running, seq}`；实测运行中 `{"canceled":false,"candidates":[],"done":false,"id":"cj-...","running":true,"seq":0}`；完成 `done:true, candidates len=18, seq=18` |
| 候选对象 | — | `{provider:"qq", provider_label:"QQ音乐", id:"004eJ8NZ2X4yeS", title, artist, album, year, track, disc, duration:205, score:0.657, confidence:"medium", cover_url:"https://y.gtimg.cn/...", lyrics:"[00:22:41]..."}` |
| `GET /api/metadata/candidatesJob/cancel?id=` | — | `{"cancelling":false,"ok":true}`（实测） |
| `GET /api/scrape?path=` | 遗留同步刮削接口，**编辑弹窗前端不使用**（弹窗用 candidatesJob 族） | `{result:{dry:true, ok:true, provider:"QQ音乐", score:0.68, song:{...}, tags:{...}}}`（实测） |
| `GET /api/scrapeJob/status` | 批量任务（batchTag.js 域已移植，勿碰） | `{"running":false,"done":false,"canceled":false,"total_missing":0,"target":0,"processed":0,"ok":0,"noop":0,"errors":0}`（实测） |
| `GET /api/scrapeJob/start` | 批量（代码契约，**未实测**——会改写测试库） | `{started:true, total_missing, total_songs, eligible_count, target, fields:[...], overwrite, skip_complete, async:true}`（scrape_job.go:239） |
| `POST /api/delete?path=` | 前端契约照抄 web.go（**未实测**，避免副作用；可经回收站/历史恢复） | 成功/失败由 edit.js deleteSong 处理（setStatus+appAlert 风格） |
| `GET /api/fnmusic/playlists?refresh=1` 等 | EditModal picker 视图用（playlists/create、playlists/tracks/add、favorites/add、favorites/remove） | 契约照抄 web.go 路由表（web.go:238-244 区域）；fnmusic.js 域已有既有封装 |

---

## 三、接线清单（App.vue 由接线方实施，本次未触碰）

App.vue 第 4 行已有注释「编辑/刮削域（EditModal/ScrapeModal）由 edit 域 worker 交付后接入」，
且第 82 行 `<SongCardList @play="playPath" @edit="placeholder" @scrape="placeholder" />`、
第 91 行 `<StatsModal ... @edit="placeholder" />` 留有待接占位；
FolderSidebar.vue 已 `emit('open-edit', path)`（原 openEditFromFolder js:6842）；
player.js:21-22 已定义 `setPlayerHooks({edit,scrape,fn})` 且消费
`hooks.edit.isEditOpenFor/readEditFormTag/getCoverCandidate/refreshAfterPlayerScrape`
与 `hooks.scrape.openScrapeResults`（player.js:435/481/490/548/738）——**本域 store 已按
该契约实现全部钩子**，接线只需装配：

```js
// App.vue <script setup> 新增：
import EditModal from './components/EditModal.vue'
import ScrapeModal from './components/ScrapeModal.vue'
import { useEditStore } from './stores/edit.js'
import { useScrapeStore } from './stores/scrape.js'
import { useSongsStore } from './stores/songs.js'
import { setPlayerHooks } from './stores/player.js'

const editStore = useEditStore()
const scrapeStore = useScrapeStore()
const songsStore = useSongsStore()

// 播放器跨域钩子（player.js 已定义消费点，只需注入）：
setPlayerHooks({ edit: editStore, scrape: scrapeStore })
// 若 hooks.fn 尚未注入，补：fn: fnMusicStore（fnmusic.js 域）

// SongCard 编辑按钮（@edit）与目录树歌曲点击（@open-edit）→ 编辑弹窗：
function editPath(p) { editStore.openEdit(p) }

// SongCard 刮削按钮（@scrape）——原码无此入口（Vue 域新增）；
// 照抄 player 预填模式（player.js:735-739）用列表缓存预填搜索表单，
// context='edit'：选中候选后回填编辑表单（openScrapeResults 内部自动处理）：
function scrapePath(p) {
  const s = songsStore.getCachedSong(p) || {}
  scrapeStore.openScrapeResults(p, 'edit', {
    title: s.title || '', artist: s.artist || '', album: s.album || '',
    year: s.year || '', track: s.track || '', disc: s.disc || '',
  })
}
```

```html
<!-- App.vue 模板：替换两处 placeholder，并在弹窗区挂载 -->
<SongCardList ... @edit="editPath" @scrape="scrapePath" />
<FolderSidebar ... @open-edit="editPath" />
<StatsModal ... @edit="editPath" />
<EditModal />
<ScrapeModal />
```

要点：EditModal/ScrapeModal 均为「store 驱动开关」的零 prop 组件
（`:open` 来自 store），挂载即生效；两弹窗互斥关系由原码语义保证
（刮削弹窗从编辑弹窗进入时编辑弹窗保持打开，closeScrapeModal 后回到编辑表单——
scrape.js 通过 editStore 钩子回写，无需 App.vue 协调）。

---

## 四、不一致处 / 简化说明（照抄语义优先）

1. **`export function useEditStore = defineStore(...)` 非法 JS** → 改 `export const`
   （与 fnmusic.js:70 等既有 store 惯例一致）。
2. **pollJob 闭包 seq → 显式传参** `pollJob(expectedSeq, after, failures)`：
   原码以闭包变量守卫过期响应；Vue setup store 内 `reqSeq.value !== seq` 判定等价。
3. **loadingText**：原「刮削中...」持续到首个 poll 响应（事件驱动）；计算属性无该
   事件边界，改为 `allCandidates.length ? '正在等待高分候选结果...' : '刮削中...'`
   （覆盖原 js:4858/4886 两分支文案）。
4. **命令式 DOM 列表 → 声明式**：renderScrapeModalCandidates 的 innerHTML 拼接改为
   `candidates` 计算属性（去重/排序/过滤逻辑照抄）+ `listPhase` 分支渲染；
   `img.onerror` 图标回退改为 `thumbFailed` reactive 映射。
5. **封面 input 重挂**：原 `ed_coverFile.value=''`（同名文件可重复选）改为
   `:key="editStore.coverInputKey"` 强制重挂，语义等价。
6. **editDraft 为内存 ref**（照抄 js:4175 `var editDraft = null`），非 localStorage
   ——原码本就不做跨会话持久化。
7. **歌单选择视图**：原 openFnPlaylistPicker 复用同一 #modal（编辑视图被替换），
   Vue 版做 EditModal 组件内 `view==='edit'|'picker'` 切换，语义照抄。
8. **候选封面保存接口**：原码无独立「保存候选封面」API——候选封面经
   `POST /api/edit` 的 `coverProvider/coverId/coverUrl` 三参落盘（editHandler
   web.go:8561 实测确认），或 `POST /api/cover/upload` 上传本地文件。两条均已实现。
9. **`/api/scrape` 为遗留同步接口**，单首刮削弹窗实际走
   `/api/metadata/candidatesJob/*`（已实测）；两者均已记录契约。
10. **未实测项**：`/api/scrapeJob/start`（会改写测试库，批量域已移植）、
    `/api/delete`（避免副作用）、fnmusic 端点（契约照抄路由表）——已在契约表标注。
11. **SongCard `@scrape` 为 Vue 域新增入口**（原 web.go 只有编辑弹窗
    scrapeSuggestBtn js:4313 与播放器 js:5695 两个刮削入口），接线建议见第三节，
    预填语义照抄 player 钩子模式。