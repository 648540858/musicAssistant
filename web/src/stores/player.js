// 播放器 store（原 internal/app/web.go js:4178-4193/5041-5890 播放器域移植）。
// 全局唯一 <audio id="sharedAudio">（原 sharedAudio js:4193）由 App.vue 提供，init() 绑定事件。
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
import { appConfirm, appAlert } from '../composables/useDialog.js'
import { parseLyricsForView, shiftLyricsTimestamps, fmtAudioTime, fmtBytes } from '../utils/format.js'
import { useSongsStore } from './songs.js'

const PLAYER_LYRIC_MANUAL_SCROLL_MS = 15000 // 原 js:4187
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
  const data = ref(null) // playerData：{path,song,tag,sources,coverSrc,hasCoverOverride,fromEdit,saveCover,lyricOffset,previewBitrate,previewTranscoded,scrapeCandidate,lyricsOnlyScrape,coverOnlyScrape,baseTag,baseSong,...}
  const seq = ref(0) // playerSeq（防陈旧响应）
  const lyrics = ref([]) // playerLyrics（parseLyricsForView 结果）
  const lyricActive = ref(-1) // playerLyricActive
  const manualScrollTs = ref(0) // playerLyricManualScrollTs
  const lyricScrollTick = ref(0) // 组件 watch 此计数器执行自动滚动（原 updatePlayerLyricHighlight 滚动段）
  const seeking = ref(false) // playerSeeking
  const loading = ref(false) // playerLoading
  const openingPath = ref('') // 正在打开/切换的歌曲 path（播放按钮 loading 用）
  const tab = ref('lyrics') // playerTab 'lyrics'|'tags'
  const curTime = ref(0) // sharedAudio.currentTime 快照（timeupdate 更新）
  const duration = ref(0) // sharedAudio.duration 快照
  const currentAudioPath = ref('') // js:5595
  const queue = ref([]) // playQueue（js:5206）
  const playlistOpen = ref(false) // playlistOpen
  const volume = ref(1) // sharedAudio.volume
  const hint = ref('') // playerHint 文案
  const errorText = ref('') // 播放错误文案（renderPlayerStateView 错误态）
  const loadingText = ref('') // 加载态文案（renderPlayerStateView 加载态）
  const fromEdit = ref(false) // playerFromEdit（js:5049）
  const scrapeSavedPath = ref('') // playerScrapeSavedPath（js:5050）
  const saveBusy = ref(false) // 保存中（playerSaveBtn disabled）
  const deleteBusy = ref(false) // 当前歌曲删除中

  // ---- 非响应式内部 ----
  let audio = null
  let recoveryAttempts = 0
  let lastAudioTime = 0
  let autoScrolling = false
  let autoScrollTimer = null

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
  const paused = ref(true) // audio 非响应式，需在 play/pause 事件里同步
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
    if (d && d.previewTranscoded === false) return '正在直接播放原始音频（该格式未勾选转码，无压缩处理）'
    const b = (d && d.previewBitrate) || 96
    return '播放使用 ' + b + 'kbps 压缩流（自动缓存加速，不修改原始音频）'
  }

  function playerDuration() {
    const d = Number(audio ? audio.duration : 0)
    if (isFinite(d) && d > 0) return d
    const sd = Number((data.value && data.value.song && data.value.song.duration) || 0)
    if (isFinite(sd) && sd > 0) return sd
    const td = Number((data.value && data.value.tag && data.value.tag.duration) || 0)
    if (isFinite(td) && td > 0) return td
    return 0
  }

  // ---- 初始化：取 <audio> 并绑定全局事件（原 5860-5890 照抄语义）----
  function init() {
    audio = document.getElementById('sharedAudio')
    if (!audio) return
    paused.value = audio.paused
    audio.addEventListener('loadedmetadata', () => { updateProgress(); updateLyricHighlight(true) })
    audio.addEventListener('durationchange', () => { updateProgress() })
    audio.addEventListener('timeupdate', () => {
      if (isFinite(audio.currentTime) && audio.currentTime > 0) lastAudioTime = audio.currentTime
      curTime.value = audio.currentTime || 0
      updateProgress()
      updateLyricHighlight(false)
    })
    audio.addEventListener('seeked', () => {
      if (isFinite(audio.currentTime) && audio.currentTime > 0) lastAudioTime = audio.currentTime
      curTime.value = audio.currentTime || 0
      updateProgress()
      updateLyricHighlight(true)
    })
    audio.addEventListener('play', () => { paused.value = false; updatePlayBtn() })
    audio.addEventListener('playing', () => { paused.value = false; loading.value = false; recoveryAttempts = 0; updatePlayBtn() })
    audio.addEventListener('waiting', () => { if (open.value) { loading.value = true; updatePlayBtn() } })
    audio.addEventListener('canplay', () => { if (open.value && !audio.paused) { loading.value = false; paused.value = false; updatePlayBtn() } })
    audio.addEventListener('pause', () => {
      if (isFinite(audio.currentTime) && audio.currentTime > 0) lastAudioTime = audio.currentTime
      paused.value = true
      updatePlayBtn()
    })
    audio.addEventListener('ended', () => { paused.value = true; loading.value = false; updatePlayBtn() })
    audio.addEventListener('error', () => {
      loading.value = false
      updatePlayBtn()
      if (!isPlayerMode.value) return
      const code = (audio.error && audio.error.code) || 0
      if (open.value && currentAudioPath.value && (code === 2 || code === 3) && recoveryAttempts < 2) {
        recoverAudio()
        return
      }
      const mediaMsg = (audio.error && audio.error.message) || ''
      hint.value = '音频加载失败: ' + (mediaMsg || '请确认文件可读且格式受支持')
      queryAudioError()
    })
  }

  function updateProgress() {
    const cur = audio ? (audio.currentTime || 0) : curTime.value
    const dur = playerDuration()
    curTime.value = cur
    duration.value = dur
    if (!seeking.value) {
      const pct = dur > 0 ? Math.max(0, Math.min(100, cur / dur * 100)) : 0
      seekPct.value = String(Math.round(pct * 10))
    }
  }
  const seekPct = ref('0') // playerSeek range value（0-1000）

  function updatePlayBtn() { /* 播放按钮状态由 loading/paused 派生，组件响应式渲染 */ }

  function updateLyricHighlight(force) {
    if (!open.value) return
    const lv = lyrics.value
    if (!lv.length || lv[0].time === null) return // 无时间戳歌词：不高亮不滚动
    const t = audio ? (audio.currentTime || 0) : curTime.value
    const offset = Number((data.value && data.value.lyricOffset) || 0)
    let idx = -1
    for (let i = 0; i < lv.length; i++) { if (lv[i].time + offset <= t + 0.12) idx = i; else break }
    const changed = idx !== lyricActive.value
    lyricActive.value = idx
    if (force) manualScrollTs.value = 0 // 用户主动跳转（进度条/快进快退/调整偏移）时恢复跟随
    // 手动阅读模式：一段时间内不强制拉回当前播放行（原 15s 规则）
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

  function savePlayerData() {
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
    api('/api/edit', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' }, body: form.toString() })
      .then(json)
      .then((j) => {
        if (j.error) throw new Error(j.error)
        if (j.song) {
          songsStore.updateSong(j.song)
          songsStore.cacheSong(d.path, j.song)
          d.song = Object.assign({}, d.song || {}, j.song)
          if (j.song.hasCover !== undefined) {
            d.hasCoverOverride = !!j.song.hasCover
            d.coverSrc = j.song.hasCover ? (base + '/api/cover?path=' + encodeURIComponent(d.path) + '&t=' + (j.song.updated || Date.now())) : null
          }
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
        let savedMsg = '保存成功，数据已写入文件'
        if (wasLyricsOnly) savedMsg = '保存成功，歌词已写入文件'
        else if (wasCoverOnly) savedMsg = '保存成功，封面已写入文件'
        if (shiftLyrics) savedMsg += '，歌词时间偏移已应用'
        hint.value = savedMsg
        setStatus('保存成功')
      })
      .catch((e) => {
        hint.value = '保存失败: ' + ((e && e.message) || e)
        setStatus('保存失败: ' + ((e && e.message) || e))
        appAlert('保存失败: ' + ((e && e.message) || e))
      })
      .finally(() => { saveBusy.value = false })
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
        previewTranscoded: !!(j && j.preview_transcoded),
        scrapeCandidate: null, lyricsOnlyScrape: false, coverOnlyScrape: false,
      }
      capturePlayerBase(data.value)
      if (j.song) songsStore.cacheSong(path, j.song)
      audio.pause()
      recoveryAttempts = 0
      lastAudioTime = 0
      currentAudioPath.value = path
      audio.src = base + '/api/audio?path=' + encodeURIComponent(path) + '&preview=1'
      audio.load()
      loading.value = true
      tab.value = 'lyrics'
      loadingText.value = ''
      renderPlayerView()
      queueAdd(data.value)
      try {
        const pr = audio.play()
        if (pr && pr.catch) pr.catch((e) => { loading.value = false; showPlayerError(e) })
      } catch (e) { /* noop */ }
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
    try { audio.pause(); audio.removeAttribute('src'); audio.load() } catch (e) { /* noop */ }
    open.value = false
    loading.value = false
    seeking.value = false
    recoveryAttempts = 0
    lastAudioTime = 0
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
    if (audio.paused) {
      loading.value = true
      try {
        const pr = audio.play()
        if (pr && pr.catch) pr.catch((e) => { loading.value = false; showPlayerError(e) })
      } catch (e) { loading.value = false; showPlayerError(e); return }
    } else {
      audio.pause()
      loading.value = false
    }
  }
  function seekBy(delta) {
    const dur = playerDuration()
    let t = (audio.currentTime || 0) + delta
    if (t < 0) t = 0
    if (dur > 0 && t > dur) t = dur
    try { audio.currentTime = t } catch (e) { /* noop */ }
    curTime.value = t
    updateProgress()
    updateLyricHighlight(true)
  }
  function seekToTime(t) {
    try { audio.currentTime = Math.max(0, t) } catch (e) { /* noop */ }
    curTime.value = audio.currentTime || 0
    updateProgress()
    updateLyricHighlight(true)
  }
  function commitSeek(pctValue) {
    if (!seeking.value) return
    const dur = playerDuration()
    if (dur > 0) { try { audio.currentTime = (parseFloat(pctValue) / 1000) * dur } catch (e) { /* noop */ } }
    seeking.value = false
    updateProgress()
    updateLyricHighlight(true)
  }
  function beginSeek() { seeking.value = true }
  function setVolume(v) { volume.value = parseFloat(v); if (audio) audio.volume = parseFloat(v) }
  function setTab(t) {
    tab.value = t
    if (t === 'lyrics') updateLyricHighlight(true)
  }

  // 歌词行点击（原 lv.onclick）：跳到该行时间，暂停则播放
  function seekToLyric(time) {
    const lyrOff = Number((data.value && data.value.lyricOffset) || 0)
    seekToTime(Math.max(0, parseFloat(time) + lyrOff))
    if (audio.paused) {
      loading.value = true
      try {
        const pr = audio.play()
        if (pr && pr.catch) pr.catch((e) => { loading.value = false; showPlayerError(e) })
      } catch (e) { loading.value = false; showPlayerError(e) }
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

  // ---- 音频恢复（原 recoverPlayerAudio 照抄）----
  function recoverAudio() {
    if (!currentAudioPath.value) return
    if (recoveryAttempts >= 2) return
    recoveryAttempts++
    let t = (isFinite(audio.currentTime) && audio.currentTime > 0) ? audio.currentTime : lastAudioTime
    if (t < 0) t = 0
    loading.value = true
    hint.value = '音频连接中断，正在恢复播放...'
    const url = base + '/api/audio?path=' + encodeURIComponent(currentAudioPath.value) + '&preview=1&_r=' + Date.now()
    let resumed = false
    const resumePlayback = () => {
      if (resumed) return
      resumed = true
      try { if (t > 0) audio.currentTime = t } catch (e) { /* noop */ }
      try {
        const pr = audio.play()
        if (pr && pr.catch) pr.catch((e) => { loading.value = false; showPlayerError(e) })
      } catch (e) { loading.value = false; showPlayerError(e) }
    }
    const onReady = () => {
      audio.removeEventListener('loadedmetadata', onReady)
      audio.removeEventListener('canplay', onReady)
      resumePlayback()
    }
    audio.addEventListener('loadedmetadata', onReady)
    audio.addEventListener('canplay', onReady)
    audio.src = url
    audio.load()
    setTimeout(resumePlayback, 1500)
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
    const ok = await appConfirm('确认将“' + name + '”移入回收站？\n可在操作历史中撤销恢复。', { title: '移入回收站', okText: '移入回收站' })
    if (!ok) return
    deleteBusy.value = true
    const focusPath = songsStore.pickSelectionBeforeDelete([p])
    try { audio.pause() } catch (e) { /* noop */ }
    setStatus('正在移入回收站...')
    try {
      const r = await api('/api/delete?path=' + encodeURIComponent(p), { method: 'POST' })
      const j = await json(r)
      if (!r.ok) throw new Error(j.error || ('HTTP ' + r.status))
      // 编辑弹窗同曲打开时关闭（原 closeModal 语义由 edit 钩子处理）
      if (hooks.edit && hooks.edit.isEditOpenFor && hooks.edit.isEditOpenFor(p) && hooks.edit.closeEdit) hooks.edit.closeEdit()
      scrapeSavedPath.value = ''
      close()
      songsStore.removeSongs([p])
      songsStore.selectSong(focusPath || '', !!focusPath)
      setStatus('已移入回收站: ' + p)
      showToast('已移入回收站')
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
    fromEdit, scrapeSavedPath, saveBusy, deleteBusy,
    hasCover, coverSrc, hasTimedLyrics, canSave, playbarVisible, paused,
    titleText, artistText, albumText, prevPath, nextPath, bitrateLabel,
    pbPrevPath, pbNextPath, hasScrape, hasFn,
    init, playerDuration, updateProgress, updateLyricHighlight,
    onLyricManualScroll, beginAutoScroll, lyricCenterTarget,
    savePlayerData, cancelPendingData, applyLyricsCandidate, applyCoverCandidate, applyScrapeCandidate,
    openSong, close, minimize, restore, switchSong,
    togglePlay, seekBy, seekToTime, commitSeek, beginSeek, setVolume, setTab, seekToLyric,
    adjustLyricOffset, recoverAudio, showPlayerError,
    queueAdd, queueClear, togglePlaylist, playlistCover,
    deleteCurrent, scrapeIntoPlayer, fnIsFavorite, fnToggleFavorite, tagRows,
    getStoredLyricOffset, previewBitrateLabel, capturePlayerBase, renderPlayerView,
  }
})