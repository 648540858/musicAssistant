// 播放器 store（原 internal/app/web.go js:4178-4193/5041-5890 播放器域移植）。
// 播放路径：audio/engine.js 的 MAOP 引擎（WebCodecs Opus 解码 + Web Audio 输出），
// 不再使用 <audio> 元素。seek = 按 start 毫秒参数重新开流（后端按时长定位）。
// 状态对照：open=playerOpen、minimized=playerMinimized、data=playerData、seq=playerSeq、
// lyrics=playerLyrics、lyricActive=playerLyricActive、manualScrollTs=playerLyricManualScrollTs、
// seeking=playerSeeking、loading=playerLoading、tab=playerTab、currentAudioPath、
// queue=playQueue、playlistOpen=playlistOpen。
// 歌词偏移 localStorage 'ma_player_lyric_offsets_v1'（原 5480-5500）照抄。
// 跨域钩子（编辑/刮削/飞牛域移植后注册）：setPlayerHooks({edit,scrape,fn})——未注册时对应按钮隐藏。
import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json, base } from '../api/client.js'
import { setStatus, showToast } from '../composables/useToast.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { parseLyricsForView, shiftLyricsTimestamps, fmtAudioTime, fmtBytes } from '../utils/format.js'
import { useSongsStore } from './songs.js'
import { MaopEngine } from '../audio/engine.js'
import { NativeAudioEngine } from '../audio/nativeEngine.js'
import { createPlaybackLock } from '../audio/playbackLock.js'

const PLAYER_LYRIC_MANUAL_SCROLL_MS = 5000 // 手动滚动停止 5s 后恢复歌词自动跟随
const LYRIC_OFFSET_KEY = 'ma_player_lyric_offsets_v1' // 原 js:5480

// 跨域钩子注册表（null=域未移植，相关按钮不渲染）
const hooks = { edit: null, scrape: null, fn: null }
export function setPlayerHooks(h) { Object.assign(hooks, h || {}) }

export const usePlayerStore = defineStore('player', () => {
  const songsStore = useSongsStore()

  // ---- 响应式状态 ----
  const open = ref(false) // playerOpen
  const minimized = ref(false) // playerMinimized
  const isPlayerMode = ref(false) // isPlayerMode（js:4178）
  const data = ref(null) // playerData：{path,song,tag,sources,coverSrc,hasCoverOverride,fromEdit,saveCover,lyricOffset,previewBitrate,scrapeCandidate,lyricsOnlyScrape,coverOnlyScrape,baseTag,baseSong,...}
  const seq = ref(0) // playerSeq（防陈旧响应）
  const lyrics = ref([]) // playerLyrics（parseLyricsForView 结果）
  const lyricActive = ref(-1) // playerLyricActive
  const manualScrollTs = ref(0) // playerLyricManualScrollTs
  const lyricScrollTick = ref(0) // 组件 watch 此计数器执行自动滚动（原 updatePlayerLyricHighlight 滚动段）
  const seeking = ref(false) // playerSeeking
  const loading = ref(false) // playerLoading
  const openingPath = ref('') // 正在打开/切换的歌曲 path（播放按钮 loading 用）
  const tab = ref('lyrics') // playerTab 'lyrics'|'tags'
  const curTime = ref(0) // 引擎播放位置快照（100ms tick 更新）
  const duration = ref(0) // 曲目时长快照（来自歌曲元数据）
  const currentAudioPath = ref('') // js:5595
  const queue = ref([]) // playQueue（js:5206）
  const playlistOpen = ref(false) // playlistOpen
  const volume = ref(1) // 引擎输出增益
  const hint = ref('') // playerHint 文案
  const errorText = ref('') // 播放错误文案（renderPlayerStateView 错误态）
  const loadingText = ref('') // 加载态文案（renderPlayerStateView 加载态）
  const fromEdit = ref(false) // playerFromEdit（js:5049）
  const scrapeSavedPath = ref('') // playerScrapeSavedPath（js:5050）
  const saveBusy = ref(false) // 保存中（playerSaveBtn disabled）
  const deleteBusy = ref(false) // 当前歌曲删除中
  const playbackMode = ref('maop') // 当前播放模式：'maop'=WebCodecs Opus 流；'native'=<audio> 回退（非安全环境/无 WebCodecs）
  const nativeRoute = ref('') // native 模式下当前取流方式：'direct'=原始文件直出；'mp3'=MP3 转码流

  // ---- 非响应式内部 ----
  let engine = null // 当前活跃引擎（maopEngine 或 nativeEngine）
  let maopEngine = null
  let nativeEngine = null
  let playbackLock = null
  let opusChecked = false // WebCodecs opus 解码支持已检测（首次播放前异步完成）
  let opusSupported = true // 检测结果；不支持时回落到 native 引擎
  const forceMp3Paths = new Set() // 原生直出失败后已降级为 MP3 的 path（每曲仅降级一次）
  const canPlayCache = new Map() // MIME → canPlayType 结果缓存
  let insecureToastShown = false // 非安全环境一次性提示去重
  let streamActive = false // 当前是否有活跃流（可 resume）；页面离开销毁后为 false
  let audioUrl = '' // 当前流的完整 URL（恢复/seek 时重建）
  let recoveryAttempts = 0
  let endedHandled = false // 防止 finished() 在 tick 中重复触发结束处理
  let autoScrolling = false
  let autoScrollTimer = null
  let tickTimer = null

  // ---- 歌词偏移 localStorage（原 5480-5500 照抄）----
  function getStoredLyricOffsets() {
    try {
      const raw = window.localStorage ? window.localStorage.getItem(LYRIC_OFFSET_KEY) : ''
      if (!raw) return {}
      const obj = JSON.parse(raw)
      return (obj && typeof obj === 'object') ? obj : {}
    } catch (e) { return {} }
  }
  function getStoredLyricOffset(path) {
    if (!path) return 0
    const map = getStoredLyricOffsets()
    const v = Number(map[path] || 0)
    return isFinite(v) ? v : 0
  }
  function saveStoredLyricOffset(path, val) {
    if (!path) return
    try {
      if (!window.localStorage) return
      const map = getStoredLyricOffsets()
      if (!val) delete map[path]
      else map[path] = val
      window.localStorage.setItem(LYRIC_OFFSET_KEY, JSON.stringify(map))
    } catch (e) { /* noop */ }
  }

  // ---- 派生状态 ----
  const hasCover = computed(() => {
    const d = data.value
    if (!d) return false
    return d.hasCoverOverride !== undefined ? !!d.hasCoverOverride : !!(d.song && d.song.hasCover)
  })
  const coverSrc = computed(() => {
    const d = data.value
    if (!d) return ''
    return d.coverSrc || (base + '/api/cover?path=' + encodeURIComponent(d.path) + '&t=' + ((d.song && d.song.updated) || Date.now()))
  })
  const hasTimedLyrics = computed(() => lyrics.value.length > 0 && lyrics.value[0].time !== null)
  const canSave = computed(() => {
    const d = data.value
    if (!d) return false
    return !!(d.scrapeCandidate || d.fromEdit || (Number(d.lyricOffset) !== 0 && hasTimedLyrics.value))
  })
  const playbarVisible = computed(() => {
    // 原 updatePlaybar 互斥逻辑：全屏播放窗展示时隐藏底部状态栏
    if (open.value && !minimized.value) return false
    if (!currentAudioPath.value && !open.value && !loading.value) return false
    return true
  })
  const paused = ref(true) // 引擎播放意图状态（start/pause/resume/结束 时同步）
  const titleText = computed(() => {
    const d = data.value || {}
    const s = d.song || {}, tag = d.tag || {}
    return tag.title || s.title || '(无标题)'
  })
  const artistText = computed(() => {
    const d = data.value || {}
    const s = d.song || {}, tag = d.tag || {}
    return tag.artist || (s.unknownArtist ? '未知歌手' : (s.artist || '未知歌手'))
  })
  const albumText = computed(() => {
    const d = data.value || {}
    const s = d.song || {}, tag = d.tag || {}
    return tag.album || s.album || ''
  })
  const prevPath = computed(() => (data.value ? songsStore.getNeighborPath(data.value.path, -1) : null))
  const nextPath = computed(() => (data.value ? songsStore.getNeighborPath(data.value.path, 1) : null))
  // playbar 上一首/下一首（原 initPlaybar：getNeighborPath((playerData&&playerData.path)||currentAudioPath,±1)）
  const pbPrevPath = computed(() => songsStore.getNeighborPath((data.value && data.value.path) || currentAudioPath.value, -1))
  const pbNextPath = computed(() => songsStore.getNeighborPath((data.value && data.value.path) || currentAudioPath.value, 1))
  // 跨域钩子就绪标志（组件据此决定是否渲染刮削/收藏按钮）
  const hasScrape = computed(() => !!hooks.scrape)
  const hasFn = computed(() => !!hooks.fn)
  const bitrateLabel = computed(() => previewBitrateLabel())

  function previewBitrateLabel() {
    const d = data.value
    const b = (d && d.previewBitrate) || 96
    if (playbackMode.value === 'native') {
      if (nativeRoute.value !== 'mp3') return '原生直出播放原始音频（不转码，不修改原始音频）'
      return '播放使用 ' + b + 'kbps MP3 转码流（自动缓存加速，不修改原始音频）'
    }
    return '播放使用 ' + b + 'kbps Opus 流（自动缓存加速，不修改原始音频）'
  }

  function playerDuration() {
    const d = data.value
    if (!d) return 0
    const sd = Number((d.song && d.song.duration) || 0)
    if (isFinite(sd) && sd > 0) return sd
    const td = Number((d.tag && d.tag.duration) || 0)
    if (isFinite(td) && td > 0) return td
    return 0
  }

  // 浏览器可原生直出的格式（格式→MIME）；DSD/APE/WMA 支持不可靠，始终走 MP3 转码。
  const NATIVE_MIME = {
    mp3: 'audio/mpeg', flac: 'audio/flac', m4a: 'audio/mp4', m4b: 'audio/mp4', mp4: 'audio/mp4',
    ogg: 'audio/ogg', oga: 'audio/ogg', wav: 'audio/wav', aac: 'audio/aac', aif: 'audio/aiff', aiff: 'audio/aiff',
  }
  const NEVER_DIRECT = { dsf: 1, dff: 1, ape: 1, wma: 1 }

  function canPlayMime(mime) {
    if (canPlayCache.has(mime)) return canPlayCache.get(mime)
    let ok = false
    try {
      const a = document.createElement('audio')
      ok = !!(a.canPlayType && a.canPlayType(mime))
    } catch (e) { ok = false }
    canPlayCache.set(mime, ok)
    return ok
  }

  // native 模式取流方式：浏览器可原生播放且未被降级 → direct；否则 mp3 转码流。
  function nativeSourceFor(path) {
    if (forceMp3Paths.has(path)) return { route: 'mp3', mime: 'audio/mpeg' }
    const ext = String(path || '').split('.').pop().toLowerCase()
    const mime = NATIVE_MIME[ext] || ''
    if (mime && !NEVER_DIRECT[ext] && canPlayMime(mime)) return { route: 'direct', mime }
    return { route: 'mp3', mime: 'audio/mpeg' }
  }

  // 播放 URL：start 为 seek 起点（毫秒；Opus/MP3 流由后端按 20ms 网格对齐）。
  // - maop：/api/audio（Opus/MAOP 流）
  // - native+direct：/api/audioNative（原始文件直出，支持 Range，浏览器内可直接 seek）
  // - native+mp3：/api/audio?fmt=mp3（MP3 转码流）
  function audioUrlFor(path, startMs) {
    if (playbackMode.value === 'native') {
      if (nativeRoute.value !== 'mp3') return base + '/api/audioNative?path=' + encodeURIComponent(path)
      const u = base + '/api/audio?path=' + encodeURIComponent(path) + '&fmt=mp3'
      return startMs > 0 ? (u + '&start=' + Math.round(startMs)) : u
    }
    const u = base + '/api/audio?path=' + encodeURIComponent(path)
    return startMs > 0 ? (u + '&start=' + Math.round(startMs)) : u
  }

  // 播放模式判定：非安全上下文（普通 HTTP 局域网地址）WebCodecs 不可用 → native；
  // 安全上下文检测 WebCodecs Opus 解码能力：支持 → maop，否则 → native。
  async function resolvePlaybackMode() {
    if (!isSecureContext()) return 'native'
    if (!opusChecked) {
      await MaopEngine.checkOpusSupport().then((ok) => {
        opusChecked = true
        opusSupported = ok
      }).catch(() => { opusChecked = true; opusSupported = false })
    }
    return opusSupported ? 'maop' : 'native'
  }

  // 选择当前引擎：停用另一引擎并同步音量。
  function selectEngine(mode) {
    playbackMode.value = mode
    const want = (mode === 'native') ? nativeEngine : maopEngine
    if (engine === want) return engine
    if (engine) {
      try { engine.stop() } catch (e) { /* noop */ }
      try { engine.pause() } catch (e) { /* noop */ }
    }
    engine = want
    if (engine) { try { engine.setVolume(volume.value) } catch (e) { /* noop */ } }
    return engine
  }

  // 打开歌曲前确定播放模式与取流方式（可能需要等待 opus 能力检测）。
  async function preparePlaybackRoute(path) {
    const mode = await resolvePlaybackMode()
    selectEngine(mode)
    if (mode === 'native') nativeRoute.value = nativeSourceFor(path).route
    else nativeRoute.value = ''
  }

  function streamFlag() {
    return playbackMode.value !== 'native' || nativeRoute.value === 'mp3'
  }

  function attachEngineHandlers(eng, kind) {
    eng.onReady = () => {
      if (engine !== eng) return
      loading.value = false
      recoveryAttempts = 0
      if (eng.playing) paused.value = false
    }
    eng.onError = (msg, errKind) => handleEngineError(kind, msg, errKind)
  }

  // 引擎错误统一处理：能力类错误自动切换到回退路径；原生直出失败降级 MP3 转码（每曲一次）；
  // 网络类中断自动恢复（至多 2 次，从当前位置重新开流）；4xx / 格式不支持为确定性错误不重试。
  function handleEngineError(kind, msg, errKind) {
    loading.value = false
    paused.value = true
    if (kind === 'maop' && /解码器不可用|不支持的解码输出格式/.test(msg)) {
      opusChecked = true
      opusSupported = false
      const p = currentAudioPath.value
      if (p) {
        selectEngine('native')
        nativeRoute.value = nativeSourceFor(p).route
        hint.value = 'WebCodecs 不可用，已切换为原生播放'
        loading.value = true
        endedHandled = false
        const t = curTime.value
        startPlayback(audioUrlFor(p, Math.round(t * 1000)), t)
        return
      }
    }
    if (kind === 'native' && errKind === 'unsupported' && playbackMode.value === 'native' && nativeRoute.value === 'direct') {
      const p = currentAudioPath.value
      if (p && !forceMp3Paths.has(p)) {
        forceMp3Paths.add(p)
        nativeRoute.value = 'mp3'
        hint.value = '原始文件无法直接播放，已切换为 MP3 转码播放'
        loading.value = true
        endedHandled = false
        const t = engine ? engine.position() : curTime.value
        startPlayback(audioUrlFor(p, Math.round(t * 1000)), t)
        return
      }
    }
    if (currentAudioPath.value && errKind !== 'unsupported' && recoveryAttempts < 2 && !/^HTTP 4/.test(msg)) {
      recoveryAttempts++
      const t = engine ? engine.position() : curTime.value
      hint.value = '音频连接中断，正在恢复播放...'
      loading.value = true
      endedHandled = false
      startPlayback(audioUrlFor(currentAudioPath.value, Math.round(t * 1000)), t)
      return
    }
    hint.value = '播放失败: ' + msg
    queryAudioError()
  }

  // ---- 初始化：创建引擎 + 100ms 位置 tick（替代原 <audio> 事件绑定）----
  // 幂等：重复调用不会覆盖 engine 导致旧引擎泄漏。
  function init() {
    if (engine) return
    maopEngine = new MaopEngine()
    nativeEngine = new NativeAudioEngine()
    attachEngineHandlers(maopEngine, 'maop')
    attachEngineHandlers(nativeEngine, 'native')
    engine = maopEngine // 初始引擎；实际模式在 preparePlaybackRoute 中按环境确定
    // 真实能力检测（AudioDecoder.isConfigSupported opus）：异步进行，不阻塞页面加载。
    MaopEngine.checkOpusSupport().then((ok) => {
      opusChecked = true
      opusSupported = ok
    }).catch(() => { opusChecked = true; opusSupported = false })
    playbackLock = createPlaybackLock({
      onTakenOver: () => {
        // 其他页面开始/恢复播放：本页自动暂停（不关闭流，用户可手动抢回）
        if (!engine) return
        if (engine.playing || !paused.value) {
          try { engine.pause() } catch (e) { /* noop */ }
          paused.value = true
          loading.value = false
          setStatus('已在其他页面播放，本页已暂停')
        }
      },
    })
    if (typeof window !== 'undefined' && window.addEventListener) {
      window.addEventListener('pagehide', onPageHide)
      window.addEventListener('beforeunload', onPageHide)
      window.addEventListener('pageshow', onPageShow)
    }
    if (!tickTimer) tickTimer = setInterval(playerTick, 100)
  }

  // 安全环境检测：WebCodecs 解码器仅在安全上下文（HTTPS / localhost / 本机地址）中可获取；
  // 非安全上下文（普通 HTTP 局域网地址）自动使用 native 回退播放。
  // isSecureContext 为标准标志，老环境无此标志时按协议/主机名兜底判断。
  function isSecureContext() {
    if (typeof window !== 'undefined' && typeof window.isSecureContext === 'boolean') return window.isSecureContext
    try {
      const loc = window.location
      if (/^https:|^wss:/.test(loc.protocol)) return true
      return /^(localhost|127\.0\.0\.1|\[::1\])$/.test(loc.hostname)
    } catch (e) { return true }
  }

  // 播放页入口提示：非安全环境自动使用原生回退播放，仅一次性非阻塞提示（不再弹窗拦截）。
  function warnIfInsecureContext() {
    if (isSecureContext() || insecureToastShown) return
    insecureToastShown = true
    setStatus('当前为非安全环境，已使用原生播放模式')
    showToast('当前为非安全环境，已自动切换为原生播放')
  }

  // 所有进入播放意图的入口统一走此包装：先抢占跨页面播放权，再开流。
  // 模式（maop/native）与环境（非安全上下文/无 WebCodecs）已在准备阶段决定，不再硬拦截。
  function startPlayback(url, startSec) {
    if (!engine) return
    if (playbackLock) playbackLock.claim()
    streamActive = true
    engine.start(url, startSec, { stream: streamFlag() })
  }

  function claimPlayback() {
    if (playbackLock) playbackLock.claim()
  }

  // 页面离开（关闭标签页/刷新/跳转）：停止全部音频并释放设备，通知其他页面释放。
  function onPageHide() {
    if (!engine) return
    try { engine.destroy() } catch (e) { /* noop */ }
    streamActive = false
    if (tickTimer) { clearInterval(tickTimer); tickTimer = null }
    if (playbackLock) playbackLock.release()
    recoveryAttempts = 0
    endedHandled = false
    paused.value = true
    loading.value = false
  }

  // bfcache 恢复：已销毁引擎上下文，复位为停止状态，不自动播放；重新点击可重建播放。
  function onPageShow(ev) {
    if (!ev || !ev.persisted) return
    streamActive = false
    recoveryAttempts = 0
    endedHandled = false
    paused.value = true
    loading.value = false
    curTime.value = 0
    if (engine && !tickTimer) tickTimer = setInterval(playerTick, 100)
  }

  // 组件卸载清理（App.vue onBeforeUnmount）：移除监听、关闭通道与音频上下文。
  function dispose() {
    if (typeof window !== 'undefined' && window.removeEventListener) {
      window.removeEventListener('pagehide', onPageHide)
      window.removeEventListener('beforeunload', onPageHide)
      window.removeEventListener('pageshow', onPageShow)
    }
    if (tickTimer) { clearInterval(tickTimer); tickTimer = null }
    if (playbackLock) {
      try { playbackLock.release() } catch (e) { /* noop */ }
      try { playbackLock.dispose() } catch (e) { /* noop */ }
      playbackLock = null
    }
    if (engine) {
      try { engine.destroy() } catch (e) { /* noop */ }
      engine = null
    }
    if (maopEngine) { try { maopEngine.destroy() } catch (e) { /* noop */ } }
    if (nativeEngine) { try { nativeEngine.destroy() } catch (e) { /* noop */ } }
    maopEngine = null
    nativeEngine = null
    streamActive = false
    paused.value = true
    loading.value = false
  }

  function playerTick() {
    if (!engine || !currentAudioPath.value) return
    if (engine.finished() && !endedHandled) {
      endedHandled = true
      paused.value = true
      loading.value = false
    }
    const t = engine.position()
    if (isFinite(t)) curTime.value = t
    updateProgress()
    updateLyricHighlight(false)
  }

  function updateProgress() {
    const cur = engine ? engine.position() : curTime.value
    const dur = playerDuration()
    curTime.value = cur
    duration.value = dur
    if (!seeking.value) {
      const pct = dur > 0 ? Math.max(0, Math.min(100, cur / dur * 100)) : 0
      seekPct.value = String(Math.round(pct * 10))
    }
  }
  const seekPct = ref('0') // playerSeek range value（0-1000）

  function updateLyricHighlight(force) {
    if (!open.value) return
    const lv = lyrics.value
    if (!lv.length || lv[0].time === null) return // 无时间戳歌词：不高亮不滚动
    const t = curTime.value
    const offset = Number((data.value && data.value.lyricOffset) || 0)
    let idx = -1
    for (let i = 0; i < lv.length; i++) { if (lv[i].time + offset <= t + 0.12) idx = i; else break }
    const changed = idx !== lyricActive.value
    lyricActive.value = idx
    if (force) manualScrollTs.value = 0 // 用户主动跳转（进度条/快进快退/调整偏移）时恢复跟随
    // 手动滚动期间暂停自动拉回；停止手动滚动 5s 后自动交还控制，恢复跟随当前播放行
    if (manualScrollTs.value && (Date.now() - manualScrollTs.value) < PLAYER_LYRIC_MANUAL_SCROLL_MS) return
    if (manualScrollTs.value) manualScrollTs.value = 0
    if (idx >= 0) lyricScrollTick.value++ // 组件据此执行居中滚动
  }

  // 歌词容器手动滚动（组件 scroll 监听调用）：偏离当前行 → 暂停自动跟随；滑回附近 → 恢复
  function onLyricManualScroll(containerScrollTop, containerHeight, targetTop) {
    if (autoScrolling) return
    if (targetTop >= 0 && Math.abs(containerScrollTop - targetTop) <= Math.max(60, containerHeight * 0.25)) {
      manualScrollTs.value = 0
      return
    }
    manualScrollTs.value = Date.now()
  }

  // 组件自动滚动完成后回调（原 autoScrolling 700ms 锁）
  function beginAutoScroll() {
    autoScrolling = true
    clearTimeout(autoScrollTimer)
    autoScrollTimer = setTimeout(() => { autoScrolling = false; autoScrollTimer = null }, 700)
  }

  function lyricCenterTarget(activeIndex, lineHeightNodes, containerHeight) {
    if (activeIndex < 0 || activeIndex >= lineHeightNodes.length) return -1
    const node = lineHeightNodes[activeIndex]
    const target = node.offsetTop - containerHeight / 2 + node.clientHeight / 2
    return target < 0 ? 0 : target
  }

  // ---- capturePlayerBase / cancel / apply 候选 / save（原 5700-5855 照抄）----
  function copyPlayerObj(obj) { return Object.assign({}, obj || {}) }
  function capturePlayerBase(d) {
    if (!d) return
    d.baseTag = copyPlayerObj(d.tag)
    d.baseSong = copyPlayerObj(d.song)
    d.baseCoverSrc = d.coverSrc
    d.baseHasCoverOverride = d.hasCoverOverride
    d.baseSaveCover = d.saveCover ? copyPlayerObj(d.saveCover) : null
    d.baseFromEdit = !!d.fromEdit
  }

  function cancelPendingData() {
    const d = data.value
    if (!d) return
    if (d.baseTag === undefined && d.baseSong === undefined) return
    d.tag = copyPlayerObj(d.baseTag)
    d.song = copyPlayerObj(d.baseSong)
    d.coverSrc = d.baseCoverSrc
    d.hasCoverOverride = d.baseHasCoverOverride
    d.saveCover = d.baseSaveCover ? copyPlayerObj(d.baseSaveCover) : null
    d.fromEdit = !!d.baseFromEdit
    d.scrapeCandidate = null
    d.lyricsOnlyScrape = false
    d.coverOnlyScrape = false
    d.lyricOffset = 0
    saveStoredLyricOffset(d.path, 0)
    renderPlayerView()
    setStatus('已恢复之前的歌曲数据')
    showToast('已取消已加载的数据')
  }

  function applyLyricsCandidate(c) {
    if (!data.value || !c) return
    const lyr = String(c.lyrics || '').trim()
    if (!lyr) return
    const d = data.value
    d.scrapeCandidate = c
    d.lyricsOnlyScrape = true
    d.coverOnlyScrape = false
    d.tag = Object.assign({}, d.tag || {})
    d.tag.lyrics = c.lyrics
    d.song = Object.assign({}, d.song || {})
    d.song.hasLyrics = true
    renderPlayerView()
    setStatus('已载入歌词候选，点击保存写入歌词')
  }

  function applyCoverCandidate(c) {
    if (!data.value || !c || !String(c.cover_url || '').trim()) return
    const d = data.value
    d.scrapeCandidate = c
    d.coverOnlyScrape = true
    d.lyricsOnlyScrape = false
    d.coverSrc = base + '/api/coverPreview?provider=' + encodeURIComponent(c.provider) + '&id=' + encodeURIComponent(c.id || '') + '&cover_url=' + encodeURIComponent(c.cover_url)
    d.hasCoverOverride = true
    d.saveCover = { provider: c.provider || '', id: c.id || '', cover_url: c.cover_url }
    renderPlayerView()
    setStatus('已载入封面候选，点击保存写入封面')
  }

  function applyScrapeCandidate(c) {
    if (!data.value || !c) return
    const d = data.value
    d.scrapeCandidate = c
    d.lyricsOnlyScrape = false
    d.coverOnlyScrape = false
    d.tag = Object.assign({}, d.tag || {})
    const map = { title: c.title, artist: c.artist, album: c.album, year: c.year, track: c.track, disc: c.disc, lyrics: c.lyrics }
    for (const k of Object.keys(map)) {
      if (String(map[k] || '').trim() !== '') d.tag[k] = map[k]
    }
    d.song = Object.assign({}, d.song || {})
    d.song.title = d.tag.title || d.song.title
    d.song.artist = d.tag.artist || d.song.artist
    d.song.album = d.tag.album || d.song.album
    d.song.year = d.tag.year || d.song.year
    d.song.track = d.tag.track || d.song.track
    d.song.disc = d.tag.disc || d.song.disc
    d.song.hasLyrics = !!String(d.tag.lyrics || '').trim()
    if (c.cover_url) {
      d.coverSrc = base + '/api/coverPreview?provider=' + encodeURIComponent(c.provider) + '&id=' + encodeURIComponent(c.id || '') + '&cover_url=' + encodeURIComponent(c.cover_url)
      d.hasCoverOverride = true
      d.saveCover = { provider: c.provider || '', id: c.id || '', cover_url: c.cover_url }
    } else {
      d.saveCover = null
    }
    renderPlayerView()
    setStatus('已载入刮削候选，点击保存写入文件')
  }

  // renderPlayerView：重新解析歌词并重置高亮（原 renderPlayerView 的状态段；模板由组件响应式渲染）
  function renderPlayerView() {
    const d = data.value
    if (!d) return
    const lyricsText = String((d.tag && d.tag.lyrics) || '')
    lyrics.value = parseLyricsForView(lyricsText)
    lyricActive.value = -1
    manualScrollTs.value = 0
    autoScrolling = false
    clearTimeout(autoScrollTimer)
    autoScrollTimer = null
    hint.value = computeHint()
  }

  function computeHint() {
    const d = data.value
    if (!d) return ''
    const lyricOff = Number(d.lyricOffset) || 0
    if (d.scrapeCandidate) {
      const t = d.tag || {}
      if (d.lyricsOnlyScrape) return '已载入歌词候选：' + String(t.title || '') + ' - ' + String(t.artist || '') + '，点击右上角“保存”写入歌词'
      if (d.coverOnlyScrape) return '已载入封面候选：' + String(t.title || '') + ' - ' + String(t.artist || '') + '，点击右上角“保存”写入封面'
      return '已载入刮削候选：' + String(t.title || '') + ' - ' + String(t.artist || '') + '，点击右上角“保存”写入文件'
    }
    if (d.fromEdit) return '当前显示编辑页中尚未保存的内容，点击右上角“保存”写入文件'
    if (lyricOff !== 0 && hasTimedLyrics.value) return '歌词时间已调整 ' + (lyricOff > 0 ? '+' : '') + lyricOff.toFixed(1) + ' 秒，点击右上角“保存”写入歌词文件'
    return previewBitrateLabel()
  }

  function applyPlayerSavedState(d, j, opts) {
    const { repaired, wasLyricsOnly, wasCoverOnly, shiftLyrics, lyricsOut, names, t } = opts
    if (j.song) {
      songsStore.updateSong(j.song)
      songsStore.cacheSong(d.path, j.song)
      d.song = Object.assign({}, d.song || {}, j.song)
      if (j.song.hasCover !== undefined) {
        d.hasCoverOverride = !!j.song.hasCover
        d.coverSrc = j.song.hasCover ? (base + '/api/cover?path=' + encodeURIComponent(d.path) + '&t=' + (j.song.updated || Date.now())) : null
      }
    }
    if (repaired) {
      d.tag = Object.assign({}, d.tag || {})
      if (!wasLyricsOnly && !wasCoverOnly) {
        for (const n of names) {
          if (n === 'lyrics') d.tag.lyrics = lyricsOut
          else if (t[n] !== undefined && t[n] !== null) d.tag[n] = String(t[n])
        }
      } else if (wasLyricsOnly || shiftLyrics) {
        d.tag.lyrics = lyricsOut
      }
      d.tag.supportedWrite = true
    }
    d.scrapeCandidate = null
    d.lyricsOnlyScrape = false
    d.coverOnlyScrape = false
    if (shiftLyrics) {
      d.tag = Object.assign({}, d.tag || {})
      d.tag.lyrics = lyricsOut
      d.lyricOffset = 0
      saveStoredLyricOffset(d.path, 0)
    }
    if (!wasLyricsOnly) d.saveCover = null
    d.fromEdit = false
    d.baseFromEdit = false
    capturePlayerBase(d)
    fromEdit.value = false
    // 编辑弹窗同曲打开时：标记播放器内刮削保存路径（closePlayer 时刷新编辑表单）
    if (hooks.edit && hooks.edit.isEditOpenFor && hooks.edit.isEditOpenFor(d.path)) {
      scrapeSavedPath.value = d.path
    }
    renderPlayerView()
    let savedMsg = repaired ? '修复并保存成功' : '保存成功，数据已写入文件'
    if (!repaired && wasLyricsOnly) savedMsg = '保存成功，歌词已写入文件'
    else if (!repaired && wasCoverOnly) savedMsg = '保存成功，封面已写入文件'
    if (shiftLyrics) savedMsg += '，歌词时间偏移已应用'
    hint.value = savedMsg
    setStatus(repaired ? '修复并保存完成' : '保存成功')
    if (repaired) {
      showToast('修复并保存成功')
      songsStore.reload()
    }
  }

  async function savePlayerData() {
    const d = data.value
    if (!d) return
    const lyricOff = Number(d.lyricOffset) || 0
    const timed = hasTimedLyrics.value
    const shiftLyrics = (lyricOff !== 0 && timed && String((d.tag || {}).lyrics || '').trim() !== '')
    if (!d.scrapeCandidate && !d.fromEdit && !shiftLyrics) return
    saveBusy.value = true
    const form = new URLSearchParams()
    form.append('path', d.path)
    const names = ['title', 'artist', 'album', 'year', 'track', 'disc', 'lyrics']
    const t = d.tag || {}
    let lyricsOut = String(t.lyrics || '')
    if (shiftLyrics) lyricsOut = shiftLyricsTimestamps(lyricsOut, lyricOff)
    const wasLyricsOnly = !!d.lyricsOnlyScrape
    const wasCoverOnly = !!d.coverOnlyScrape
    if (wasLyricsOnly) {
      if (lyricsOut.trim() !== '') form.append('lyrics', lyricsOut)
    } else if (!wasCoverOnly) {
      for (const n of names) {
        const v = (n === 'lyrics') ? lyricsOut : t[n]
        if (v !== undefined && v !== null && String(v) !== '') form.append(n, String(v))
      }
    }
    form.append('overwrite', 'all')
    let coverInfo = null
    if (!wasLyricsOnly) {
      if (d.scrapeCandidate && d.scrapeCandidate.cover_url) {
        coverInfo = { provider: d.scrapeCandidate.provider || '', id: d.scrapeCandidate.id || '', cover_url: d.scrapeCandidate.cover_url }
      } else if (d.saveCover && d.saveCover.cover_url) {
        coverInfo = d.saveCover
      }
    }
    if (coverInfo) {
      form.append('coverProvider', coverInfo.provider || '')
      form.append('coverId', coverInfo.id || '')
      form.append('coverUrl', coverInfo.cover_url || '')
    }
    const opts = { wasLyricsOnly, wasCoverOnly, shiftLyrics, lyricsOut, names, t }
    let repairing = false
    try {
      const r = await api('/api/edit', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' }, body: form.toString() })
      let j
      try {
        j = await json(r)
      } catch (e) {
        if (e && e.repairRequired) {
          const ok = await appConfirm(
            '保存失败: ' + ((e && e.message) || e) + '\n\n该文件容器无法写入标签，但音频可以解码。是否重新封装为 FLAC 并写入当前信息？\n原文件会备份到回收站，文件较大时可能需要较长时间。',
            { title: '修复文件并保存', okText: '修复并保存', cancelText: '取消' }
          )
          if (!ok) {
            hint.value = '保存失败（未修复）'
            setStatus('已取消修复，原文件未改动')
            return
          }
          repairing = true
          hint.value = '正在重新封装为 FLAC...'
          setStatus('修复中...')
          const rr = await api('/api/repair', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' }, body: form.toString() })
          j = await json(rr)
          if (j.error) throw new Error(j.error)
          applyPlayerSavedState(d, j, Object.assign({ repaired: true }, opts))
          return
        }
        throw e
      }
      if (j.error) throw new Error(j.error)
      applyPlayerSavedState(d, j, Object.assign({ repaired: false }, opts))
    } catch (e) {
      const msg = String((e && e.message) || e)
      if (repairing) {
        hint.value = '修复失败: ' + msg
        setStatus('修复失败: ' + msg)
        appAlert('修复失败: ' + msg)
      } else {
        hint.value = '保存失败: ' + msg
        setStatus('保存失败: ' + msg)
        appAlert('保存失败: ' + msg)
      }
    } finally {
      saveBusy.value = false
    }
  }

  // ---- 打开/关闭/切换（原 5066-5190 照抄语义）----
  async function openSong(path, opts) {
    if (!path) return
    const s = ++seq.value
    fromEdit.value = !!(opts && opts.fromEdit)
    open.value = true
    isPlayerMode.value = true
    seeking.value = false
    const wasMinimized = minimized.value
    const stayMinimized = !!(opts && opts.keepMinimized) && wasMinimized
    minimized.value = stayMinimized
    errorText.value = ''
    loadingText.value = '正在加载歌曲信息...'
    hint.value = ''
    openingPath.value = path
    try {
      const r = await api('/api/song?path=' + encodeURIComponent(path))
      const j = await json(r)
      if (s !== seq.value) return
      if (j.error) throw new Error(j.error)
      const psong = Object.assign({}, j.song || {})
      const ptag = Object.assign({}, j.tag || {})
      const psources = j.sources || {}
      let coverSrcOverride = null
      let hasCoverOverride = undefined
      let saveCover = null
      // fromEdit：读取编辑表单未保存内容（原 readEditFormTag + editCoverFromCandidate）
      if (opts && opts.fromEdit && hooks.edit) {
        const ft = hooks.edit.readEditFormTag ? hooks.edit.readEditFormTag() : {}
        for (const k of Object.keys(ft)) ptag[k] = ft[k]
        psong.title = ptag.title || psong.title
        psong.artist = ptag.artist || psong.artist
        psong.album = ptag.album || psong.album
        psong.year = ptag.year || psong.year
        psong.track = ptag.track || psong.track
        psong.disc = ptag.disc || psong.disc
        psong.hasLyrics = !!String(ptag.lyrics || '').trim()
        const cand = hooks.edit.getCoverCandidate ? hooks.edit.getCoverCandidate() : null
        if (cand && cand.cover_url) {
          coverSrcOverride = base + '/api/coverPreview?provider=' + encodeURIComponent(cand.provider) + '&id=' + encodeURIComponent(cand.id || '') + '&cover_url=' + encodeURIComponent(cand.cover_url)
          hasCoverOverride = true
          saveCover = { provider: cand.provider || '', id: cand.id || '', cover_url: cand.cover_url }
        }
      }
      data.value = {
        path, song: psong, tag: ptag, sources: psources,
        coverSrc: coverSrcOverride, hasCoverOverride,
        fromEdit: !!(opts && opts.fromEdit), saveCover,
        lyricOffset: getStoredLyricOffset(path),
        previewBitrate: (j && j.preview_bitrate) || 96,
        scrapeCandidate: null, lyricsOnlyScrape: false, coverOnlyScrape: false,
      }
      capturePlayerBase(data.value)
      if (j.song) songsStore.cacheSong(path, j.song)
      currentAudioPath.value = path
      await preparePlaybackRoute(path) // 非安全环境/无 WebCodecs → native 回退；否则 maop
      if (s !== seq.value) return
      if (engine) engine.stop() // 中断上一首的流/解码器
      recoveryAttempts = 0
      endedHandled = false
      audioUrl = audioUrlFor(path, 0)
      startPlayback(audioUrl, 0)
      loading.value = true
      tab.value = 'lyrics'
      loadingText.value = ''
      renderPlayerView()
      queueAdd(data.value)
    } catch (e) {
      if (s !== seq.value) return
      loadingText.value = ''
      loading.value = false
      const msg = '加载歌曲失败: ' + ((e && e.message) || e)
      errorText.value = msg
      setStatus('播放失败: ' + ((e && e.message) || e))
    } finally {
      if (s === seq.value) openingPath.value = ''
    }
  }

  function close() {
    seq.value++
    try { engine.stop() } catch (e) { /* noop */ }
    try { engine.pause() } catch (e) { /* noop */ } // 挂起输出，确保立即静音
    streamActive = false
    audioUrl = ''
    open.value = false
    loading.value = false
    seeking.value = false
    recoveryAttempts = 0
    endedHandled = false
    paused.value = true
    isPlayerMode.value = false
    minimized.value = false
    playlistOpen.value = false
    currentAudioPath.value = ''
    errorText.value = ''
    loadingText.value = ''
    openingPath.value = ''
    const savedPath = scrapeSavedPath.value
    scrapeSavedPath.value = ''
    // 播放器内刮削保存后刷新编辑表单（原 refreshEditAfterPlayerScrape）
    if (savedPath && hooks.edit && hooks.edit.isEditOpenFor && hooks.edit.isEditOpenFor(savedPath)) {
      hooks.edit.refreshAfterPlayerScrape(savedPath)
    }
  }

  function minimize() {
    minimized.value = true
    setStatus('播放窗口已最小化，可在底部状态条恢复')
  }
  function restore() {
    minimized.value = false
  }
  function switchSong(path, keepMinimized) {
    openSong(path, keepMinimized ? { keepMinimized: true } : undefined)
  }

  // ---- 播放控制 ----
  function togglePlay() {
    if (!engine || !currentAudioPath.value) return
    if (engine.finished()) { // 播完后再按播放：从头重新开流
      endedHandled = false
      loading.value = true
      startPlayback(audioUrlFor(currentAudioPath.value, 0), 0)
      return
    }
    if (engine.playing) {
      engine.pause()
      paused.value = true
      loading.value = false
    } else {
      if (!streamActive) { // 页面离开/销毁后无活跃流：从当前进度重新开流
        loading.value = true
        endedHandled = false
        startPlayback(audioUrlFor(currentAudioPath.value, Math.round(curTime.value * 1000)), curTime.value)
        return
      }
      claimPlayback()
      engine.resume()
      paused.value = false
    }
  }

  // seek 统一入口：Opus/MP3 流按目标秒重新开流（后端 start 参数定位，缓存命中时极快）；
  // 原生直出（浏览器可 seek 的原始文件）直接设置 currentTime，不重建请求。
  function seekTo(t) {
    if (!engine || !currentAudioPath.value) return
    const dur = playerDuration()
    let target = Math.max(0, Number(t) || 0)
    if (dur > 0 && target > dur) target = dur
    const wasPlaying = engine.playing
    endedHandled = false
    if (playbackMode.value === 'native' && nativeRoute.value === 'direct') {
      const ok = engine.seek ? engine.seek(target) : false
      if (ok) {
        streamActive = true
        curTime.value = target
        updateProgress()
        updateLyricHighlight(true)
        return
      }
    }
    const startMs = Math.round(target * 1000)
    audioUrl = audioUrlFor(currentAudioPath.value, startMs)
    if (wasPlaying) {
      startPlayback(audioUrl, target)
    } else {
      streamActive = true
      engine.start(audioUrl, target, { stream: streamFlag() })
      engine.pause() // 暂停中 seek：保持暂停（新流静默待恢复）
    }
    curTime.value = target
    updateProgress()
    updateLyricHighlight(true)
  }
  function seekBy(delta) {
    seekTo((engine ? engine.position() : curTime.value) + delta)
  }
  function seekToTime(t) {
    seekTo(Math.max(0, t))
  }
  function commitSeek(pctValue) {
    if (!seeking.value) return
    const dur = playerDuration()
    if (dur > 0) seekTo((parseFloat(pctValue) / 1000) * dur)
    seeking.value = false
    updateProgress()
    updateLyricHighlight(true)
  }
  function beginSeek() { seeking.value = true }
  function setVolume(v) { volume.value = parseFloat(v); if (engine) engine.setVolume(parseFloat(v)) }
  function setTab(t) {
    tab.value = t
    if (t === 'lyrics') updateLyricHighlight(true)
  }

  // 歌词行点击（原 lv.onclick）：跳到该行时间，暂停则播放
  function seekToLyric(time) {
    const lyrOff = Number((data.value && data.value.lyricOffset) || 0)
    seekTo(Math.max(0, parseFloat(time) + lyrOff))
    if (engine && !engine.playing) {
      loading.value = true
      claimPlayback()
      engine.resume()
      paused.value = false
    }
  }

  function adjustLyricOffset(delta) {
    const d = data.value
    if (!d) return
    let next = Math.round((Number(d.lyricOffset) + delta) * 10) / 10
    if (next > 30) next = 30
    if (next < -30) next = -30
    d.lyricOffset = next
    saveStoredLyricOffset(d.path, next)
    updateLyricHighlight(true)
    if (!d.scrapeCandidate && !d.fromEdit && lyrics.value.length && lyrics.value[0].time !== null) {
      hint.value = (next === 0) ? previewBitrateLabel() : ('歌词时间已调整 ' + (next > 0 ? '+' : '') + next.toFixed(1) + ' 秒，点击右上角“保存”写入歌词文件')
    }
    showToast('歌词已' + (delta < 0 ? '提前' : '延后') + ' 0.5 秒（当前偏移 ' + (next > 0 ? '+' : '') + next.toFixed(1) + ' 秒）')
  }

  // ---- 音频恢复（引擎 onError 自动重试至多 2 次；此函数保留供外部调用）----
  function recoverAudio() {
    if (!engine || !currentAudioPath.value) return
    if (recoveryAttempts >= 2) return
    recoveryAttempts++
    const t = engine.position()
    loading.value = true
    hint.value = '音频连接中断，正在恢复播放...'
    endedHandled = false
    startPlayback(audioUrlFor(currentAudioPath.value, Math.round(t * 1000)), t)
  }

  function queryAudioError() {
    if (!currentAudioPath.value) return
    api('/api/audioError?path=' + encodeURIComponent(currentAudioPath.value))
      .then(json)
      .then((j) => { if (j && j.error) hint.value = '播放失败: ' + j.error })
      .catch(() => { /* noop */ })
  }

  function showPlayerError(e) {
    const fallback = '播放失败: ' + ((e && e.message) || e)
    hint.value = fallback
    queryAudioError()
  }

  // ---- 播放队列（原 5206-5240 照抄）----
  function queueAdd(d) {
    const s = d.song || {}, tag = d.tag || {}
    for (const it of queue.value) { if (it.path === d.path) return }
    queue.value.push({
      path: d.path,
      title: tag.title || s.title || '(无标题)',
      artist: tag.artist || s.artist || '未知歌手',
      album: tag.album || s.album || '',
      duration: s.duration || 0,
      hasCover: !!s.hasCover,
      coverSrc: d.coverSrc || null,
    })
  }
  function queueClear() { queue.value = [] }
  function togglePlaylist(force) {
    playlistOpen.value = (force === undefined) ? !playlistOpen.value : !!force
  }
  function playlistCover(item) {
    return item.coverSrc || (base + '/api/cover?path=' + encodeURIComponent(item.path))
  }

  // ---- 播放器内删除（原 deleteCurrentPlayerSong 照抄）----
  async function deleteCurrent(btnPath) {
    if (deleteBusy.value) return
    const p = btnPath || (data.value && data.value.path) || currentAudioPath.value
    if (!p) return
    const song = (data.value && data.value.song) || songsStore.getCachedSong(p) || {}
    const name = song.title || p
    const ok = await appConfirm('确认将“' + name + '”移入回收站？\n可在操作历史中撤销恢复。', { title: '删除文件', okText: '移入回收站', extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    deleteBusy.value = true
    const focusPath = songsStore.pickSelectionBeforeDelete([p])
    try { engine.pause() } catch (e) { /* noop */ }
    setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
    try {
      const r = await api('/api/delete?path=' + encodeURIComponent(p) + (permanent ? '&permanent=1' : ''), { method: 'POST' })
      const j = await json(r)
      if (!r.ok) throw new Error(j.error || ('HTTP ' + r.status))
      // 编辑弹窗同曲打开时关闭（原 closeModal 语义由 edit 钩子处理）
      if (hooks.edit && hooks.edit.isEditOpenFor && hooks.edit.isEditOpenFor(p) && hooks.edit.closeEdit) hooks.edit.closeEdit()
      scrapeSavedPath.value = ''
      close()
      songsStore.removeSongs([p])
      songsStore.selectSong(focusPath || '', !!focusPath)
      setStatus((permanent ? '已彻底删除: ' : '已移入回收站: ') + p)
      showToast(permanent ? '已彻底删除' : '已移入回收站')
    } catch (e) {
      setStatus('删除失败: ' + ((e && e.message) || e))
      appAlert('删除失败: ' + ((e && e.message) || e))
    } finally {
      deleteBusy.value = false
    }
  }

  // ---- 跨域钩子入口 ----
  function scrapeIntoPlayer(mode) {
    const d = data.value
    if (!d || !hooks.scrape) return
    const t = d.tag || {}
    hooks.scrape.openScrapeResults(d.path, 'player', {
      title: t.title || '', artist: t.artist || '', album: t.album || '',
      year: t.year || '', track: t.track || '', disc: t.disc || '',
    }, { lyricsOnly: mode === 'lyrics', coverOnly: mode === 'cover' })
  }
  function fnIsFavorite(path) { return hooks.fn ? hooks.fn.isFavorite(path) : false }
  async function fnToggleFavorite(path) {
    if (!hooks.fn || !hooks.fn.toggleFavorite) return
    await hooks.fn.toggleFavorite(path)
  }

  // 标签页数据（原 renderPlayerView tags 段）
  function tagRows() {
    const d = data.value
    if (!d) return []
    const s = d.song || {}, tag = d.tag || {}
    const rows = []
    const tr = (k, v, full) => rows.push({ k, v: (v == null || v === '') ? '-' : String(v), full: !!full })
    tr('标题', tag.title || s.title); tr('歌手', tag.artist || (s.unknownArtist ? '未知歌手' : s.artist))
    tr('专辑', tag.album || s.album); tr('年份', tag.year || s.year); tr('曲目号', tag.track || s.track); tr('碟号', tag.disc || s.disc)
    tr('格式', String(s.format || '').toUpperCase())
    tr('时长', fmtAudioTime(isFinite(playerDuration()) && playerDuration() > 0 ? playerDuration() : (s.duration || 0)))
    tr('文件大小', fmtBytes(s.size))
    tr('文件路径', s.path || d.path)
    tr('更新时间', s.updated ? new Date(s.updated * 1000).toLocaleString() : '-')
    tr('封面', hasCover.value ? ('有' + (tag.coverMime ? (' · ' + tag.coverMime) : '') + (tag.cover ? (' · ' + fmtBytes(tag.cover)) : '')) : '无')
    const lyricsText = String(tag.lyrics || '')
    if (lyricsText) tr('歌词全文', lyricsText, true)
    return rows
  }

  return {
    open, minimized, isPlayerMode, data, seq, lyrics, lyricActive, manualScrollTs,
    lyricScrollTick, seeking, loading, openingPath, tab, curTime, duration, seekPct,
    currentAudioPath, queue, playlistOpen, volume, hint, errorText, loadingText,
    playbackMode, nativeRoute,
    fromEdit, scrapeSavedPath, saveBusy, deleteBusy,
    hasCover, coverSrc, hasTimedLyrics, canSave, playbarVisible, paused,
    titleText, artistText, albumText, prevPath, nextPath, bitrateLabel,
    pbPrevPath, pbNextPath, hasScrape, hasFn,
    init, dispose, playerDuration, updateProgress, updateLyricHighlight,
    onLyricManualScroll, beginAutoScroll, lyricCenterTarget,
    savePlayerData, cancelPendingData, applyLyricsCandidate, applyCoverCandidate, applyScrapeCandidate,
    openSong, close, minimize, restore, switchSong,
    togglePlay, seekBy, seekToTime, commitSeek, beginSeek, setVolume, setTab, seekToLyric,
    adjustLyricOffset, recoverAudio, showPlayerError, warnIfInsecureContext,
    queueAdd, queueClear, togglePlaylist, playlistCover,
    deleteCurrent, scrapeIntoPlayer, fnIsFavorite, fnToggleFavorite, tagRows,
    getStoredLyricOffset, previewBitrateLabel, capturePlayerBase, renderPlayerView,
  }
})