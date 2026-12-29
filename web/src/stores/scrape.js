// 刮削弹窗 store（原 web.go openScrapeModal/closeScrapeModal/openScrapeCandidateEditor/
// renderCandEditor/confirmCandEditorSelection/applyCandidateFieldsToPlayer/renderScrapeModalScaffold/
// openScrapeResults/renderScrapeModalCandidates/stopScrapeCandidates/fetchScrapeCandidates/
// selectScrapeCandidate js:4524-5043 移植）。
// 单首刮削弹窗为编辑上下文与播放器上下文共用状态机（scrapeModalContext/Path/Candidates/
// AllCandidates/Query/LyricsOnly/CoverOnly/Values/ReqSeq/JobId/JobRunning，照抄 js:4524-4534）。
// ReqSeq 丢弃过期响应、增量轮询游标 after=j.seq、350ms 续轮询/800ms 重试/failures>5 上限
// 语义照抄 js:4915-5028。批量任务轮询在 batchTag.js（另一域），此处仅单首弹窗轮询。
import { defineStore } from 'pinia'
import { reactive, ref, computed } from 'vue'
import { api, json, base } from '../api/client.js'
import { setStatus, showToast } from '../composables/useToast.js'
import { fmtAudioTime, fileTitleFromPath } from '../utils/format.js'
import { usePlayerStore } from './player.js'
import { useEditStore } from './edit.js'

// 刮削搜索字段（照抄 scrapeFieldsHtml defs js:4732）
export const SCRAPE_FIELD_DEFS = [
  ['title', '歌名'],
  ['artist', '歌手'],
  ['album', '专辑'],
  ['year', '年份'],
  ['track', '曲目号'],
  ['disc', '碟号'],
]
// 候选编辑器字段（照抄 renderCandEditor textFields + lyrics + cover js:4596-4620）
export const CAND_EDITOR_FIELDS = [
  ['title', '标题'],
  ['artist', '歌手'],
  ['album', '专辑'],
  ['year', '年份'],
  ['track', '曲目号'],
  ['disc', '碟号'],
  ['lyrics', '歌词'],
  ['cover', '封面'],
]

export function coverPreviewUrl(c) {
  return base + '/api/coverPreview?provider=' + encodeURIComponent(c.provider || '') +
    '&id=' + encodeURIComponent(c.id || '') + '&cover_url=' + encodeURIComponent(c.cover_url || '')
}

export const useScrapeStore = defineStore('scrape', () => {
  const playerStore = usePlayerStore()

  // ---- 弹窗状态（照抄 js:4524-4534）----
  const open = ref(false)
  const title = ref('刮削结果')
  const context = ref(null) // 'edit' | 'player'
  const path = ref('') // scrapeModalPath
  const allCandidates = ref([]) // scrapeModalAllCandidates
  const query = ref('') // scrapeModalQuery
  const lyricsOnly = ref(false)
  const coverOnly = ref(false)
  const values = reactive({ title: '', artist: '', album: '', year: '', track: '', disc: '' }) // scrapeModalValues
  const reqSeq = ref(0)
  const jobId = ref('')
  const jobRunning = ref(false)
  const mode = ref('text') // 'text' 文本搜索刮削 | 'fingerprint' 指纹刮削
  const stage = ref('') // 指纹任务阶段：fingerprint | library | acoustid | done
  const note = ref('') // 指纹任务结束说明（例如未命中原因）

  // ---- 候选列表 UI 状态 ----
  const listHidden = ref(true) // scrapeModalList.hidden（player 上下文初始隐藏）
  const placeholderText = ref('') // scrapeListPlaceholder
  const runDisabled = ref(false)
  const runBusy = ref(false) // 「刮削中...」+ ma-spinner
  const stopHidden = ref(true) // scrapeStopBtn.hidden
  const fieldHint = ref('') // scrapeFieldHint
  const listError = ref('') // warn div「刮削失败: ...」
  const listStarted = ref(false) // fetch 已开始（区分「刮削中...」与占位文案）
  let pollTimer = null

  // 过滤后候选（renderScrapeModalCandidates 的 cands 计算，Vue 版为计算属性）
  const candidates = computed(() => {
    const all = allCandidates.value || []
    const out = []
    for (const c of all) {
      if (context.value === 'player' && lyricsOnly.value && !String(c.lyrics || '').trim()) continue
      if (context.value === 'player' && coverOnly.value && !String(c.cover_url || '').trim()) continue
      out.push(c)
    }
    return out
  })
  const listPhase = computed(() => {
    if (listStarted.value && !candidates.value.length && !listError.value) {
      return jobRunning.value ? 'loading' : 'ready-empty' // 见 placeholderMsg
    }
    if (listError.value) return 'error'
    return candidates.value.length ? 'ready' : 'idle'
  })
  // 指纹任务阶段文案
  function stageHint(st) {
    switch (st) {
      case 'fingerprint': return '正在计算音频指纹...'
      case 'library': return '正在匹配库内指纹...'
      case 'acoustid': return '正在调用 AcoustID 在线识别...'
      default: return '正在指纹刮削...'
    }
  }
  const loadingText = computed(() => {
    if (mode.value === 'fingerprint') return stageHint(stage.value)
    // 照抄 js:4858/4886：首响应前为「刮削中...」；有 allCandidates 但过滤后为空且仍在刮削时为「正在等待高分候选结果...」
    return allCandidates.value.length ? '正在等待高分候选结果...' : '刮削中...'
  })
  const placeholderMsg = computed(() => {
    if (mode.value === 'fingerprint') {
      // 无结果时直接展示简短提示，不拼接冗长的未命中原因说明。
      return '未检索到歌曲'
    }
    let msg = '未找到匹配候选（可修改上方字段后点击“重新刮削”重试）'
    if (context.value === 'player' && lyricsOnly.value) msg = '未找到包含歌词的候选（可修改上方字段后点击“重新刮削”重试）'
    else if (context.value === 'player' && coverOnly.value) msg = '未找到包含封面的候选（可修改上方字段后点击“重新刮削”重试）'
    return msg
  })
  const infoText = computed(() => {
    const n = candidates.value.length
    let useTip = '点击卡片整套使用，或点击卡片右上角编辑按钮勾选字段'
    if (mode.value === 'fingerprint') {
      const srcTip = '点击卡片整套使用，或点击卡片右上角编辑按钮勾选字段'
      return '指纹匹配找到 ' + n + ' 个候选，' + srcTip +
        (jobRunning.value ? '（' + stageHint(stage.value) + '）' : (note.value ? '（' + note.value + '）' : ''))
    }
    let filterTip = ''
    if (context.value === 'player' && lyricsOnly.value) { useTip = '点击卡片使用歌词，或点击右上角编辑按钮勾选字段'; filterTip = '（仅显示有歌词）' }
    else if (context.value === 'player' && coverOnly.value) { useTip = '点击卡片使用封面，或点击右上角编辑按钮勾选字段'; filterTip = '（仅显示有封面）' }
    return '查询词：' + (query.value || '') + '；找到 ' + n + ' 个候选' + filterTip + '，' + useTip +
      (jobRunning.value ? '（仍在继续刮削其他数据源...）' : '')
  })

  // ---- 候选二次编辑器（照抄 js:4567-4660）----
  const candEditorOpen = ref(false)
  const candEditorCandidate = ref(null)
  const candPickAll = ref(true)
  const candPicks = reactive({ title: true, artist: true, album: true, year: true, track: true, disc: true, lyrics: true, cover: true })

  function candHas(field) {
    const c = candEditorCandidate.value
    if (!c) return false
    const v = field === 'cover' ? c.cover_url : (field === 'lyrics' ? c.lyrics : c[field])
    return String(v == null ? '' : v).trim() !== ''
  }
  const candEditorHeadInfo = computed(() => {
    const c = candEditorCandidate.value
    if (!c) return '候选元数据'
    const info = []
    if (c.provider_label || c.provider) info.push('来源：' + (c.provider_label || c.provider))
    if (c.confidence) info.push('匹配度：' + c.confidence)
    if (c.score !== undefined && c.score !== null) info.push('分数：' + c.score)
    if (c.duration) info.push('时长：' + fmtAudioTime(Number(c.duration) || 0))
    return info.join(' · ') || '候选元数据'
  })
  const candEditorApplyLabel = computed(() => (context.value === 'edit' ? '确认覆盖表单' : '确认应用到播放'))

  function openCandEditor(idx) {
    const c = candidates.value[idx]
    if (!c) return
    candEditorCandidate.value = c
    // renderCandEditor 的初始勾选：有值字段 checked，空字段 disabled（照抄 js:4596-4620）
    for (const [key] of CAND_EDITOR_FIELDS) candPicks[key] = candHas(key)
    candPickAll.value = true
    candEditorOpen.value = true
  }
  function closeCandEditor() {
    candEditorOpen.value = false
    candEditorCandidate.value = null // 原 closeCandEditorModal 置空
  }
  function onPickAllChange() {
    for (const [key] of CAND_EDITOR_FIELDS) if (candHas(key)) candPicks[key] = !!candPickAll.value
  }
  function onPickChange() {
    const avail = CAND_EDITOR_FIELDS.filter(([key]) => candHas(key))
    candPickAll.value = avail.length > 0 && avail.every(([key]) => candPicks[key])
  }
  // confirmCandEditorSelection（照抄 js:4641）
  function confirmCandEditor() {
    const c = candEditorCandidate.value
    if (!c) return
    const fields = {}
    let picked = 0
    for (const [key] of CAND_EDITOR_FIELDS) {
      if (candPicks[key] && !candHasDisabled(key, c)) { fields[key] = true; picked++ }
    }
    if (!picked) { showToast('请至少勾选一个字段'); return }
    const ctx = context.value
    closeCandEditor()
    if (ctx === 'edit') {
      const editStore = useEditStore()
      editStore.applyCandidateFieldsToEdit(c, fields)
      closeScrapeModal()
    } else if (ctx === 'player') {
      applyCandidateFieldsToPlayer(c, fields)
      closeScrapeModal()
    }
  }
  function candHasDisabled(key, c) {
    // disabled = 无值字段（原 checkbox disabled 不可勾选）
    const v = key === 'cover' ? c.cover_url : (key === 'lyrics' ? c.lyrics : c[key])
    return String(v == null ? '' : v).trim() === ''
  }

  // applyCandidateFieldsToPlayer（照抄 js:4698）
  function applyCandidateFieldsToPlayer(c, fields) {
    const d = playerStore.data
    if (!d || !c) return
    const keyList = Object.keys(fields || {})
    const onlyLyrics = keyList.length === 1 && fields.lyrics
    const onlyCover = keyList.length === 1 && fields.cover
    d.lyricsOnlyScrape = !!onlyLyrics
    d.coverOnlyScrape = !!onlyCover
    d.tag = Object.assign({}, d.tag || {})
    const map = { title: c.title, artist: c.artist, album: c.album, year: c.year, track: c.track, disc: c.disc, lyrics: c.lyrics }
    const applied = []
    for (const k in map) {
      if (!fields[k]) continue
      if (String(map[k] || '').trim() !== '') { d.tag[k] = map[k]; applied.push(k === 'lyrics' ? '歌词' : k) }
    }
    d.song = Object.assign({}, d.song || {})
    d.song.title = d.tag.title || d.song.title
    d.song.artist = d.tag.artist || d.song.artist
    d.song.album = d.tag.album || d.song.album
    d.song.year = d.tag.year || d.song.year
    d.song.track = d.tag.track || d.song.track
    d.song.disc = d.tag.disc || d.song.disc
    d.song.hasLyrics = !!String(d.tag.lyrics || '').trim()
    const sc = Object.assign({}, c)
    if (!fields.cover) sc.cover_url = ''
    d.scrapeCandidate = sc
    if (fields.cover && String(c.cover_url || '').trim() !== '') {
      d.coverSrc = coverPreviewUrl(c)
      d.hasCoverOverride = true
      d.saveCover = { provider: c.provider || '', id: c.id || '', cover_url: c.cover_url }
      applied.push('封面')
    }
    setStatus('已按勾选字段载入候选，点击保存写入')
  }

  // ---- openScrapeModal / closeScrapeModal（照抄 js:4535-4566）----
  function openModal(titleText) {
    title.value = titleText || '刮削结果'
    open.value = true
  }
  // 当前任务对应的取消端点（文本刮削 / 指纹刮削）
  function cancelJobRequest() {
    if (!jobId.value) return
    const ep = mode.value === 'fingerprint' ? '/api/fingerprintScrapeJob/cancel?id=' : '/api/metadata/candidatesJob/cancel?id='
    api(ep + encodeURIComponent(jobId.value)).catch(() => {})
    jobId.value = ''
  }
  function closeScrapeModal() {
    const wasRunning = jobRunning.value || !!jobId.value
    reqSeq.value++
    cancelJobRequest()
    jobRunning.value = false
    clearTimeout(pollTimer)
    pollTimer = null
    // 保留表单与刮削结果供同一首歌再次打开复用；关闭时若在刮削则复位按钮（照抄 js:4559-4565）
    if (wasRunning) {
      runDisabled.value = false
      runBusy.value = false
      stopHidden.value = true
    }
    closeCandEditor()
    open.value = false
  }

  // ---- openScrapeResults（照抄 js:4810；跨域入口：editStore.scrapeIntoEdit / player.js hooks.scrape）----
  function openScrapeResults(pathArg, contextArg, formValues, opts) {
    const p = String(pathArg || '')
    if (!p) return
    const lo = !!(contextArg === 'player' && opts && opts.lyricsOnly)
    const co = !!(contextArg === 'player' && opts && opts.coverOnly)
    let modalTitle = '刮削 - 修改字段后搜索'
    if (contextArg === 'player') {
      if (lo) modalTitle = '刮削歌词 - 修改字段后搜索'
      else if (co) modalTitle = '刮削封面 - 修改字段后搜索'
    } else {
      modalTitle = '刮削结果 - 选择后将填入编辑页'
    }
    // 同一首歌且上下文/刮削模式未变：保留表单与结果，不清空、不自动重新刮削（照抄 js:4822）
    const sameSession = path.value !== '' && path.value === p && context.value === contextArg &&
      mode.value === 'text' && lyricsOnly.value === lo && coverOnly.value === co
    if (sameSession) { openModal(modalTitle); return }
    // 换了歌曲/上下文/模式：重新赋值表单并清空结果（照抄 js:4825-4830）
    context.value = contextArg
    mode.value = 'text'
    stage.value = ''
    note.value = ''
    path.value = p
    allCandidates.value = []
    query.value = ''
    Object.assign(values, { title: '', artist: '', album: '', year: '', track: '', disc: '' })
    Object.assign(values, formValues || {})
    // 歌名为空时带入文件名（去掉扩展名），方便直接按文件名刮削。
    if (String(values.title || '').trim() === '') values.title = fileTitleFromPath(p)
    lyricsOnly.value = lo
    coverOnly.value = co
    reqSeq.value++
    listHidden.value = contextArg === 'player'
    placeholderText.value = contextArg === 'edit' ? '' : '请确认或修改刮削字段，然后点击“普通刮削”'
    runDisabled.value = false
    runBusy.value = false
    stopHidden.value = true
    fieldHint.value = ''
    listError.value = ''
    listStarted.value = false
    openModal(modalTitle)
    if (contextArg === 'edit') {
      fetchScrapeCandidates() // 照抄 js:4829：edit 上下文自动开刮
    }
  }

  // ---- fetchScrapeCandidates（照抄 js:4915）----
  function fetchScrapeCandidates() {
    const p = path.value
    if (!p) return
    // 原 readScrapeModalFields 读取 #scField_*；Vue 版表单即 values（v-model 绑定）
    cancelJobRequest()
    const seq = ++reqSeq.value
    mode.value = 'text'
    stage.value = ''
    note.value = ''
    allCandidates.value = []
    query.value = ''
    jobRunning.value = true
    runDisabled.value = true
    runBusy.value = true // 原 runBtn.disabled=true + 「刮削中...」spinner
    stopHidden.value = false
    fieldHint.value = '正在并行搜索各数据源...'
    listHidden.value = false
    listStarted.value = true
    listError.value = ''
    const params = ['path=' + encodeURIComponent(p), 'limit=10', 'lyrics=1', 'use_form=1']
    for (const f of ['title', 'artist', 'album', 'year', 'track', 'disc']) {
      params.push(f + '=' + encodeURIComponent(values[f] || ''))
    }
    api('/api/metadata/candidatesJob/start?' + params.join('&')).then(json).then((j) => {
      if (reqSeq.value !== seq) return
      if (!j.id) throw new Error(j.error || '刮削任务启动失败')
      jobId.value = j.id
      query.value = j.query || ''
      pollJob(seq, 0, 0)
    }).catch((e) => {
      if (reqSeq.value !== seq) return
      jobRunning.value = false
      runDisabled.value = false
      runBusy.value = false
      stopHidden.value = true
      fieldHint.value = ''
      listError.value = '刮削失败: ' + String((e && e.message) || e)
      setStatus('刮削失败: ' + String((e && e.message) || e))
    })
  }

  // ---- 指纹刮削：打开、启动、轮询（复用同一个刮削弹窗）----
  function openFingerprintScrape(pathArg, contextArg) {
    const p = String(pathArg || '')
    if (!p) return
    const modalTitle = contextArg === 'player' ? '指纹刮削 - 选择后将应用到播放' : '指纹刮削结果 - 选择后将填入编辑页'
    // 每次点击都重新启动指纹任务（不再有 sameSession 拦截与「重新刮削」按钮）
    cancelJobRequest()
    context.value = contextArg
    mode.value = 'fingerprint'
    path.value = p
    allCandidates.value = []
    query.value = ''
    // 表单始终展示且保持不变：切换指纹刮削时不清空字段与过滤器
    reqSeq.value++
    listHidden.value = false
    placeholderText.value = ''
    runDisabled.value = false
    runBusy.value = false
    stopHidden.value = true
    fieldHint.value = ''
    listError.value = ''
    listStarted.value = false
    stage.value = ''
    note.value = ''
    openModal(modalTitle)
    fetchFingerprintCandidates()
  }

  function fetchFingerprintCandidates() {
    const p = path.value
    if (!p) return
    cancelJobRequest()
    const seq = ++reqSeq.value
    mode.value = 'fingerprint'
    stage.value = 'fingerprint'
    note.value = ''
    allCandidates.value = []
    query.value = ''
    jobRunning.value = true
    runDisabled.value = true
    runBusy.value = true
    stopHidden.value = false
    fieldHint.value = ''
    listHidden.value = false
    listStarted.value = true
    listError.value = ''
    api('/api/fingerprintScrapeJob/start?path=' + encodeURIComponent(p)).then(json).then((j) => {
      if (reqSeq.value !== seq) return
      if (!j.id) throw new Error(j.error || '指纹刮削任务启动失败')
      jobId.value = j.id
      pollFingerprintJob(seq, 0, 0)
    }).catch((e) => {
      if (reqSeq.value !== seq) return
      jobRunning.value = false
      runDisabled.value = false
      runBusy.value = false
      stopHidden.value = true
      fieldHint.value = ''
      listError.value = '指纹刮削失败: ' + String((e && e.message) || e)
      setStatus('指纹刮削失败: ' + String((e && e.message) || e))
    })
  }

  function pollFingerprintJob(expectedSeq, after, failures) {
    if (reqSeq.value !== expectedSeq) return
    if (!open.value || !jobId.value) return
    api('/api/fingerprintScrapeJob/status?id=' + encodeURIComponent(jobId.value) + '&after=' + after).then(json).then((j) => {
      if (reqSeq.value !== expectedSeq) return
      if (j.stage) stage.value = String(j.stage)
      if (j.note) note.value = String(j.note)
      const newItems = j.candidates || []
      if (newItems.length) {
        for (const c of newItems) {
          const dup = allCandidates.value.some((o) => o.provider === c.provider && o.id === c.id &&
            o.title === c.title && o.artist === c.artist)
          if (!dup) allCandidates.value.push(c)
        }
        allCandidates.value.sort((a, b) => {
          if ((b.score || 0) !== (a.score || 0)) return (b.score || 0) - (a.score || 0)
          const ac = a.cover_url ? 1 : 0
          const bc = b.cover_url ? 1 : 0
          return bc - ac
        })
      }
      if (j.seq !== undefined) after = j.seq
      if (j.running || !j.done) {
        jobRunning.value = true
        fieldHint.value = stageHint(stage.value) + (allCandidates.value.length ? ('，已找到 ' + allCandidates.value.length + ' 个候选') : '')
        pollTimer = setTimeout(() => pollFingerprintJob(expectedSeq, after, 0), 350)
        return
      }
      jobRunning.value = false
      jobId.value = ''
      stopHidden.value = true
      if (j.canceled) {
        fieldHint.value = '指纹刮削已停止' + (allCandidates.value.length ? ('，已找到 ' + allCandidates.value.length + ' 个候选') : '')
        setStatus('指纹刮削已停止')
      } else {
        // 无候选时直接提示「未检索到歌曲」；有候选时保留任务备注。
        fieldHint.value = allCandidates.value.length ? (j.note ? String(j.note) : '') : '未检索到歌曲'
      }
      if (j.error && !allCandidates.value.length) {
        runDisabled.value = false
        runBusy.value = false
        listError.value = '指纹刮削失败: ' + String(j.error)
        setStatus('指纹刮削失败: ' + String(j.error))
        return
      }
      runDisabled.value = false
      runBusy.value = false
      listStarted.value = false
    }).catch((e) => {
      if (reqSeq.value !== expectedSeq) return
      failures++
      if (failures > 5) {
        jobRunning.value = false
        jobId.value = ''
        stopHidden.value = true
        runDisabled.value = false
        runBusy.value = false
        fieldHint.value = ''
        listError.value = '指纹刮削失败: ' + String((e && e.message) || e)
        setStatus('指纹刮削失败: ' + String((e && e.message) || e))
        return
      }
      pollTimer = setTimeout(() => pollFingerprintJob(expectedSeq, after, failures), 800)
    })
  }


  // pollJob（照抄 js:4927-5000；手动 setTimeout 递归 + reqSeq 守卫，expectedSeq 对应原闭包 seq）
  function pollJob(expectedSeq, after, failures) {
    if (reqSeq.value !== expectedSeq) return
    if (!open.value || !jobId.value) return // 原 modal hidden 或无 jobId → 停止轮询
    api('/api/metadata/candidatesJob/status?id=' + encodeURIComponent(jobId.value) + '&after=' + after).then(json).then((j) => {
      if (reqSeq.value !== expectedSeq) return
      const newItems = j.candidates || []
      if (newItems.length) {
        for (const c of newItems) {
          // 去重（照抄 js:4938-4943：provider+id+title+artist）
          const dup = allCandidates.value.some((o) => o.provider === c.provider && o.id === c.id &&
            o.title === c.title && o.artist === c.artist)
          if (!dup) allCandidates.value.push(c)
        }
        // 排序（照抄 js:4945-4949：score 降序，有封面优先）
        allCandidates.value.sort((a, b) => {
          if ((b.score || 0) !== (a.score || 0)) return (b.score || 0) - (a.score || 0)
          const ac = a.cover_url ? 1 : 0
          const bc = b.cover_url ? 1 : 0
          return bc - ac
        })
      }
      if (j.seq !== undefined) after = j.seq
      if (j.running || !j.done) {
        jobRunning.value = true
        fieldHint.value = '已找到 ' + allCandidates.value.length + ' 个高分/候选结果，仍在继续刮削...'
        pollTimer = setTimeout(() => pollJob(expectedSeq, after, 0), 350)
        return
      }
      // 任务完成（照抄 js:4958-4975）
      jobRunning.value = false
      jobId.value = ''
      stopHidden.value = true
      if (j.canceled) {
        fieldHint.value = '刮削已停止' + (allCandidates.value.length ? ('，已找到 ' + allCandidates.value.length + ' 个候选') : '')
        setStatus('刮削已停止')
      } else {
        fieldHint.value = ''
      }
      if (j.error && !allCandidates.value.length) {
        runDisabled.value = false
        runBusy.value = false
        listError.value = '刮削失败: ' + String(j.error)
        setStatus('刮削失败: ' + String(j.error))
        return
      }
      runDisabled.value = false
      runBusy.value = false
      listStarted.value = false // 进入结果态（candidates 非空时 listPhase=ready）
    }).catch((e) => {
      if (reqSeq.value !== pollSeqAtFetch()) return
      failures++
      if (failures > 5) {
        jobRunning.value = false
        jobId.value = ''
        stopHidden.value = true
        runDisabled.value = false
        runBusy.value = false
        fieldHint.value = ''
        listError.value = '刮削失败: ' + String((e && e.message) || e)
        setStatus('刮削失败: ' + String((e && e.message) || e))
        return
      }
      pollTimer = setTimeout(() => pollJob(expectedSeq, after, failures), 800)
    })
  }

  // ---- stopScrapeCandidates（照抄 js:4890）----
  function stopScrapeCandidates() {
    reqSeq.value++
    jobRunning.value = false
    clearTimeout(pollTimer)
    pollTimer = null
    cancelJobRequest()
    stopHidden.value = true
    runDisabled.value = false
    runBusy.value = false
    fieldHint.value = '已停止刮削' + (allCandidates.value.length ? ('，已找到 ' + allCandidates.value.length + ' 个候选') : '')
    setStatus('刮削已停止')
    showToast('已停止刮削')
  }

  // ---- selectScrapeCandidate（照抄 js:5029）----
  function selectScrapeCandidate(idx) {
    const c = candidates.value[idx]
    if (!c) return
    const ctx = context.value
    if (ctx === 'edit') {
      const editStore = useEditStore()
      editStore.editScrape = candidates.value.slice()
      editStore.editChosen = idx
      closeScrapeModal()
      editStore.selectEditCandidate(idx, true) // skipClose=true（原 selectEditCandidate(idx,true)）
    } else if (ctx === 'player') {
      const lo = lyricsOnly.value
      const co = coverOnly.value
      closeScrapeModal()
      if (lo) playerStore.applyLyricsCandidate(c)
      else if (co) playerStore.applyCoverCandidate(c)
      else playerStore.applyScrapeCandidate(c)
    }
  }

  return {
    open, title, context, path, allCandidates, query, lyricsOnly, coverOnly, values,
    reqSeq, jobId, jobRunning, mode, stage, note, candidates, listHidden, placeholderText,
    runDisabled, runBusy, stopHidden, fieldHint, listError, listStarted, listPhase,
    loadingText, placeholderMsg, infoText,
    candEditorOpen, candEditorCandidate, candPickAll, candPicks, candEditorHeadInfo, candEditorApplyLabel,
    openScrapeResults, openFingerprintScrape, fetchScrapeCandidates, fetchFingerprintCandidates,
    stopScrapeCandidates, selectScrapeCandidate,
    openCandEditor, closeCandEditor, confirmCandEditor, onPickAllChange, onPickChange,
    closeScrapeModal, candHas,
  }
})