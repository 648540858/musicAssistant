// 设置 store（原 web.go openSettings/renderSettingsModal js:3069-3546 移植）。
// 五个分区：音乐库(lib) / 飞牛账号(fn) / 刮削(scrape) / 音频(audio) / 日志与历史(log)。
// 除飞牛登录与音乐库目录外全部「修改后自动保存」（600ms 防抖）；音乐库目录 1s 防抖 + 失焦立即应用。

import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json, base } from '../api/client.js'
import { showToast, setStatus } from '../composables/useToast.js'

// 飞牛宿主文件选择 SDK 惰性单例（原 trimSDKPromise/getTrimSDK js:7419-7429 照抄）
let trimSDKPromise = null
export function getTrimSDK() {
  if (!trimSDKPromise) {
    trimSDKPromise = import(/* @vite-ignore */ base + '/trim-web-app.js').then((m) => new m.TrimApp())
      .catch((e) => {
        trimSDKPromise = null
        throw new Error('加载飞牛前端授权 SDK 失败: ' + String((e && e.message) || e))
      })
  }
  return trimSDKPromise
}

// 重复保留策略说明文案（原 dpdesc js:3151-3154 照抄）
const DUP_PRIORITY_DESC = {
  quality: '按音质档（无损>有损）→ 采样率/位深 → 码率（相差<10%视为相近）→ 元数据完整度 → 较小文件预选保留项',
  size: '按文件从小到大预选保留项（元数据相同时取标签更全的）',
  metadata: '按元数据完整度预选保留项，相同时再比音质与大小',
}
const RETENTION_LABELS = { '0': '不自动清理', '7': '7 天', '15': '15 天', '30': '30 天', '90': '90 天' }

export const useSettingsStore = defineStore('settings', () => {
  // ---- 原始响应 ----
  const settingsOpen = ref(false)
  const settingsLoading = ref(false)
  const settingsError = ref('') // 原 openSettings catch：'加载设置失败: ...'
  const settings = ref(null) // GET /api/settings 全量
  const fnConfig = ref(null) // GET /api/fnmusic/config
  const activeTab = ref('lib') // 'lib'|'fn'|'scrape'|'audio'|'log'（原 setNav data-tab）

  // ---- 可编辑草稿（从响应初始化）----
  const providers = ref([]) // 已勾选刮削源（原 .set-provider checked）
  const weights = ref({ title: 40, artist: 30, cover: 16, lyrics: 14 }) // 原 score_weights 默认值
  const bitrate = ref(null) // 播放码率 kbps（原 preview_bitrate）
  const dupPriority = ref(null) // 重复保留策略（原 duplicate_priority）
  const lowQualityFilters = ref([]) // 低质清理识别分类（low_quality_filters）
  const retentionDays = ref(null) // 自动清理保留期（原 history_retention_days）
  const libPath = ref('') // 音乐库目录（原 setLibPath，初始 library_roots[0]）
  const acoustIDKey = ref('') // AcoustID API Key（acoustid_key）
  const acoustIDApplyURL = ref('https://acoustid.org/login') // Key 申请页面（登录页）

  // ---- 各分区状态文案（原 scrape-hint span）----
  const scrapeStatus = ref('修改后自动保存')
  const audioStatus = ref('修改后自动保存')
  const lowQualityStatus = ref('修改后自动保存')
  const histStatus = ref('修改后自动保存')
  const acoustIDStatus = ref('修改后自动保存')
  const acoustIDTestBusy = ref(false) // 连通性测试进行中（按钮禁用）
  const acoustIDTestTone = ref('') // 连通性测试结果配色：'ok' / 'err' / ''
  const fnStatusMsg = ref('') // 飞牛登录状态文案（原 setFnStatus）
  const libStatusMsg = ref('')
  const libStatusClass = ref('scrape-hint')
  const fnLoggingIn = ref(false)
  const libApplying = ref(false)
  const permChecking = ref(false)
  const browseBusy = ref(false)

  // ---- 选项常量（原 renderSettingsModal 兜底值照抄）----
  const availableProviders = computed(() => (settings.value && settings.value.available_providers) || [])
  const bitrateOptions = computed(() => (settings.value && settings.value.preview_bitrate_options && settings.value.preview_bitrate_options.length) ? settings.value.preview_bitrate_options : [64, 96, 128, 192])
  const dupPriorityOptions = computed(() => (settings.value && settings.value.duplicate_priority_options && settings.value.duplicate_priority_options.length) ? settings.value.duplicate_priority_options : ['quality', 'size', 'metadata'])
  const dupPriorityLabels = computed(() => (settings.value && settings.value.duplicate_priority_labels) || { quality: '音质优先', size: '大小优先', metadata: '元数据优先' })
  const lowQualityOptions = computed(() => (settings.value && settings.value.low_quality_filter_options) || [])
  const lowQualityDefaults = computed(() => (settings.value && settings.value.low_quality_defaults) || [])
  const lowQualityQualityOptions = computed(() => lowQualityOptions.value.filter((o) => o.group !== 'version'))
  const lowQualityVersionOptions = computed(() => lowQualityOptions.value.filter((o) => o.group === 'version'))
  const retentionOptions = computed(() => (settings.value && settings.value.history_retention_options && settings.value.history_retention_options.length) ? settings.value.history_retention_options : [0, 7, 15, 30, 90])
  const weightSum = computed(() => {
    const w = weights.value
    const vals = [Number(w.title), Number(w.artist), Number(w.cover), Number(w.lyrics)]
    const ok = vals.every((v) => Number.isFinite(v) && v >= 0)
    return { ok, sum: ok ? Math.round(vals.reduce((a, b) => a + b, 0) * 1000) / 1000 : 0 }
  })
  const dupPriorityDesc = computed(() => DUP_PRIORITY_DESC[dupPriority.value] || '')

  // ---- 打开（原 openSettings js:3069）----
  function applySettingsResponse(s, fn) {
    settings.value = s || {}
    fnConfig.value = fn || {}
    const src = s || {}
    providers.value = (src.providers || []).slice()
    const w = src.score_weights || {}
    weights.value = {
      title: w.title != null ? Number(w.title) : 40,
      artist: w.artist != null ? Number(w.artist) : 30,
      cover: w.cover != null ? Number(w.cover) : 16,
      lyrics: w.lyrics != null ? Number(w.lyrics) : 14,
    }
    bitrate.value = src.preview_bitrate > 0 ? Number(src.preview_bitrate) : 96
    dupPriority.value = src.duplicate_priority || 'quality'
    lowQualityFilters.value = Array.isArray(src.low_quality_filters)
      ? src.low_quality_filters.slice()
      : ((src.low_quality_defaults && src.low_quality_defaults.length) ? src.low_quality_defaults.slice() : [])
    retentionDays.value = src.history_retention_days != null ? Number(src.history_retention_days) : 30
    acoustIDKey.value = src.acoustid_key ? String(src.acoustid_key) : ''
    if (src.acoustid_apply_url) acoustIDApplyURL.value = String(src.acoustid_apply_url)
    acoustIDStatus.value = acoustIDKey.value ? '已配置：指纹在线匹配已开启' : '未配置：仅使用库内指纹匹配'
    libPath.value = (src.library_roots && src.library_roots.length) ? String(src.library_roots[0]) : ''
    libLastApplied = libPath.value // 原 bindSetLibrary 的 lastApplied = 当前输入框值
    fnStatusMsg.value = (fnConfig.value && fnConfig.value.logged_in ? '状态：已登录' : '状态：未登录 / 未配置') + ((fnConfig.value && fnConfig.value.error) ? (' · ' + String(fnConfig.value.error)) : '')
    libStatusMsg.value = ''
    libStatusClass.value = 'scrape-hint'
    activeTab.value = 'lib'
  }

  let settingsOpenSeq = 0
  async function open() {
    const seq = ++settingsOpenSeq
    settingsOpen.value = true
    settingsError.value = ''
    const hasCache = !!settings.value
    // 已有缓存时先展示旧数据，后台并行刷新，避免每次打开都白屏等待
    settingsLoading.value = !hasCache
    try {
      const [s, fn] = await Promise.all([
        api('/api/settings').then(json),
        api('/api/fnmusic/config').then(json),
      ])
      if (seq !== settingsOpenSeq || !settingsOpen.value) return
      applySettingsResponse(s, fn)
    } catch (e) {
      if (seq !== settingsOpenSeq || !settingsOpen.value) return
      if (!hasCache) settingsError.value = '加载设置失败: ' + String((e && e.message) || e)
    } finally {
      if (seq === settingsOpenSeq) settingsLoading.value = false
    }
  }

  function close() {
    settingsOpen.value = false
    // 保留 settings/fnConfig 作为缓存，下次打开可立即渲染并后台刷新
  }

  function retry() { open() }

  // 仅供其它页面读取设置选项（如低质清理页）而不打开设置弹窗。
  async function ensureLoaded() {
    if (settings.value) return
    const [s, fn] = await Promise.all([
      api('/api/settings').then(json),
      api('/api/fnmusic/config').then(json),
    ])
    applySettingsResponse(s, fn)
    activeTab.value = 'lib'
  }

  // ---- 刮削自动保存（原 bindScrapeAutoSave js:3362-3406，600ms 防抖）----
  let scrapeTimer = null
  let scrapeSaving = false
  function scheduleScrapeSave() {
    if (scrapeTimer) clearTimeout(scrapeTimer)
    scrapeTimer = setTimeout(() => { scrapeTimer = null; doSaveScrape() }, 600)
  }
  async function doSaveScrape() {
    if (scrapeSaving) { scheduleScrapeSave(); return }
    if (!providers.value.length) { scrapeStatus.value = '请至少启用一个刮削数据库'; return }
    const w = weights.value
    const vals = [Number(w.title), Number(w.artist), Number(w.cover), Number(w.lyrics)]
    if (!vals.every((v) => Number.isFinite(v) && v >= 0)) { scrapeStatus.value = '权重必须为非负数字'; return }
    if (vals.reduce((a, b) => a + b, 0) <= 0) { scrapeStatus.value = '权重总和必须大于 0'; return }
    scrapeSaving = true
    scrapeStatus.value = '正在保存...'
    try {
      await json(await api('/api/settings', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ providers: providers.value.slice(), score_weights: { title: Number(w.title), artist: Number(w.artist), cover: Number(w.cover), lyrics: Number(w.lyrics) } }) }))
      scrapeSaving = false
      scrapeStatus.value = '已保存'
    } catch (e) {
      scrapeSaving = false
      const msg = String((e && e.message) || e)
      scrapeStatus.value = '保存失败: ' + msg
      showToast('保存刮削设置失败: ' + msg)
    }
  }

  // ---- 音频自动保存（原 bindAudioAutoSave js:3408-3452）----
  let audioTimer = null
  let audioSaving = false
  function scheduleAudioSave() {
    if (audioTimer) clearTimeout(audioTimer)
    audioTimer = setTimeout(() => { audioTimer = null; doSaveAudio() }, 600)
  }
  async function doSaveAudio() {
    if (audioSaving) { scheduleAudioSave(); return }
    if (bitrate.value == null) { audioStatus.value = '请选择一个播放码率'; return }
    if (dupPriority.value == null) { audioStatus.value = '请选择重复保留策略'; return }
    audioSaving = true
    audioStatus.value = '正在保存...'
    try {
      await json(await api('/api/audioSettings', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ preview_bitrate: Number(bitrate.value), duplicate_priority: dupPriority.value }) }))
      audioSaving = false
      audioStatus.value = '已保存'
      // 原 playerData.previewBitrate=sel：同步播放器码率提示
      const { usePlayerStore } = await import('./player.js')
      const ps = usePlayerStore()
      if (ps.data) ps.data.previewBitrate = Number(bitrate.value)
    } catch (e) {
      audioSaving = false
      const msg = String((e && e.message) || e)
      audioStatus.value = '保存失败: ' + msg
      showToast('保存播放设置失败: ' + msg)
    }
  }

  // ---- 低质音频识别选项自动保存（600ms 防抖）----
  let lowQualityTimer = null
  let lowQualitySaving = false
  function scheduleLowQualitySave() {
    if (lowQualityTimer) clearTimeout(lowQualityTimer)
    lowQualityTimer = setTimeout(() => { lowQualityTimer = null; doSaveLowQuality() }, 600)
  }
  async function doSaveLowQuality() {
    if (lowQualitySaving) { scheduleLowQualitySave(); return }
    lowQualitySaving = true
    lowQualityStatus.value = '正在保存...'
    try {
      const r = await api('/api/settings/lowquality', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ filters: lowQualityFilters.value.slice() }),
      }).then((resp) => json(resp))
      lowQualitySaving = false
      lowQualityStatus.value = '已保存'
      if (Array.isArray(r.filters)) lowQualityFilters.value = r.filters.slice()
      showToast('低质音频识别选项已保存')
    } catch (e) {
      lowQualitySaving = false
      const msg = String((e && e.message) || e)
      lowQualityStatus.value = '保存失败: ' + msg
      showToast('保存低质识别选项失败: ' + msg)
    }
  }

  // ---- 清理自动保存（原 bindHistoryAutoSave js:3454-3476；后端延后执行清理）----
  let histTimer = null
  let histSaving = false
  function scheduleHistSave() {
    if (histTimer) clearTimeout(histTimer)
    histTimer = setTimeout(() => { histTimer = null; doSaveHist() }, 600)
  }
  async function doSaveHist() {
    if (histSaving) { scheduleHistSave(); return }
    if (retentionDays.value == null) { histStatus.value = '请选择自动清理保留期'; return }
    histSaving = true
    histStatus.value = '正在保存...'
    try {
      await json(await api('/api/settings/history', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ history_retention_days: Number(retentionDays.value) }) }))
      histSaving = false
      histStatus.value = '已保存'
      showToast('清理设置已保存；清理将延后执行，避免误选导致立即清理')
    } catch (e) {
      histSaving = false
      const msg = String((e && e.message) || e)
      histStatus.value = '保存失败: ' + msg
      showToast('保存清理设置失败: ' + msg)
    }
  }

  // ---- AcoustID Key 自动保存（600ms 防抖；留空表示仅使用库内指纹匹配）----
  let acoustIDTimer = null
  let acoustIDSaving = false
  function scheduleAcoustIDSave() {
    if (acoustIDTimer) clearTimeout(acoustIDTimer)
    acoustIDTimer = setTimeout(() => { acoustIDTimer = null; doSaveAcoustID() }, 600)
  }
  async function doSaveAcoustID() {
    if (acoustIDSaving) { scheduleAcoustIDSave(); return }
    acoustIDSaving = true
    acoustIDStatus.value = '正在保存...'
    try {
      const r = await json(await api('/api/settings/acoustid', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ acoustid_key: String(acoustIDKey.value || '').trim() }),
      }))
      acoustIDSaving = false
      acoustIDKey.value = r.acoustid_key ? String(r.acoustid_key) : ''
      if (r.acoustid_apply_url) acoustIDApplyURL.value = String(r.acoustid_apply_url)
      acoustIDStatus.value = acoustIDKey.value ? '已保存：指纹在线匹配已开启' : '已保存：仅使用库内指纹匹配'
      showToast(acoustIDKey.value ? 'AcoustID Key 已保存，指纹在线匹配已开启' : 'AcoustID Key 已清空，仅使用库内指纹匹配')
    } catch (e) {
      acoustIDSaving = false
      const msg = String((e && e.message) || e)
      acoustIDStatus.value = '保存失败: ' + msg
      showToast('保存 AcoustID 设置失败: ' + msg)
    }
  }
  function openAcoustIDApply() {
    window.open(acoustIDApplyURL.value, '_blank', 'noopener,noreferrer')
  }

  // ---- AcoustID 服务连通性测试（「测试连接」按钮）----
  async function testAcoustIDConnectivity() {
    if (acoustIDTestBusy.value) return
    acoustIDTestBusy.value = true
    acoustIDTestTone.value = ''
    acoustIDStatus.value = '正在测试 AcoustID 服务连通性...'
    try {
      const r = await json(await api('/api/settings/acoustid/test', { method: 'POST' }))
      if (r.reachable) {
        acoustIDStatus.value = '连通性测试通过：服务可达，延迟 ' + (Math.round((r.latency_ms || 0) / 100) / 10) + ' 秒'
        acoustIDTestTone.value = 'ok'
      } else {
        acoustIDStatus.value = '连通性测试失败：' + (r.message || '未知错误')
        acoustIDTestTone.value = 'err'
      }
    } catch (e) {
      const msg = String((e && e.message) || e)
      acoustIDStatus.value = '连通性测试失败：' + msg
      acoustIDTestTone.value = 'err'
    } finally {
      acoustIDTestBusy.value = false
    }
  }

  // ---- 飞牛登录（原 bindSetFnSave js:3233-3259；留空密码=保持不变）----
  const fnUser = ref('')
  const fnPass = ref('')
  async function fnLogin() {
    if (fnLoggingIn.value) return
    const user = String(fnUser.value || '').trim()
    if (!user) { showToast('请输入飞牛音乐账号'); return }
    fnLoggingIn.value = true
    fnStatusMsg.value = '正在登录...'
    try {
      const j = await json(await api('/api/fnmusic/config', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: user, password: fnPass.value }) }))
      if (!j.ok) {
        const msg = (j && j.error) || '登录失败'
        fnStatusMsg.value = msg
        showToast('飞牛音乐登录失败: ' + msg)
        return
      }
      fnStatusMsg.value = '状态：已登录'
      fnPass.value = ''
      fnConfig.value = { ...(fnConfig.value || {}), logged_in: true, username: user, error: '' }
      showToast('飞牛音乐登录成功')
      // 原 loadFnMusicState(true)：刷新飞牛域 store（存在时才调用）
      try {
        const { useFnMusicStore } = await import('./fnmusic.js')
        const fs = useFnMusicStore()
        if (typeof fs.loadState === 'function') await fs.loadState(true)
      } catch { /* fnmusic store 未就绪时跳过 */ }
    } catch (e) {
      const msg = String((e && e.message) || e)
      fnStatusMsg.value = msg
      showToast('飞牛音乐登录失败: ' + msg)
    } finally {
      fnLoggingIn.value = false
    }
  }

  // ---- 音乐库目录（原 bindSetLibrary js:3262-3360：1s 防抖 + 失焦立即应用）----
  let libTimer = null
  let libLastApplied = ''
  async function applyLibraryPath(v, doneMsg, force) {
    const val = String(v || '').trim()
    if (!val) { if (force) showToast('请输入音乐库目录路径'); return }
    if (!force && val === libLastApplied) return // 与已应用目录相同：不重复触发扫描
    if (libApplying.value) return
    libApplying.value = true
    libStatusMsg.value = '正在设置...'
    try {
      const j = await json(await api('/api/library-root', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ paths: [val] }) }))
      const roots = (j.library_roots && j.library_roots.length) ? j.library_roots : [val]
      libStatusMsg.value = ''
      libLastApplied = val
      libPath.value = val
      showToast(doneMsg || ('音乐库目录已更新: ' + roots.join('；')))
      if (settings.value) settings.value.library_roots = roots
      if (j.scan_warning) setStatus('音乐库目录已更新，但扫描启动失败: ' + j.scan_warning)
      if (j.scan_started) setStatus('正在后台扫描新音乐库...')
      else if (j.scan_busy) setStatus('已有扫描正在进行，新音乐库目录将在下次扫描生效')
      // 原 applyLibraryRoots 后续：通知曲库 store 重扫（存在时才调用）
      try {
        const { useSongsStore } = await import('./songs.js')
        const ss = useSongsStore()
        if (typeof ss.reload === 'function') await ss.reload()
      } catch { /* 曲库 store 未就绪时跳过 */ }
    } catch (e) {
      const msg = String((e && e.message) || e)
      showToast('设置音乐库失败: ' + msg)
      libStatusMsg.value = msg
      libStatusClass.value = 'scrape-hint warn'
    } finally {
      libApplying.value = false
    }
  }
  function scheduleLibApply() {
    if (libTimer) clearTimeout(libTimer)
    libTimer = setTimeout(() => { libTimer = null; applyLibraryPath(libPath.value) }, 1000)
  }
  function flushLibApply() {
    if (libTimer) { clearTimeout(libTimer); libTimer = null }
    applyLibraryPath(libPath.value)
  }

  // 归一化飞牛文件选择框返回值（原 pickResultToPath js:3296-3319 照抄）
  function pickResultToPath(r) {
    if (r == null) return ''
    if (typeof r === 'string') {
      const s = r.trim()
      if (!s) return ''
      if (s.charAt(0) === '[' || s.charAt(0) === '{') {
        try { return pickResultToPath(JSON.parse(s)) } catch { return s }
      }
      return s
    }
    if (Array.isArray(r)) {
      for (let i = 0; i < r.length; i++) { const pa = pickResultToPath(r[i]); if (pa) return pa }
      return ''
    }
    if (typeof r === 'object') {
      const pk = ['path', 'fullPath', 'filePath', 'dir', 'dirPath']
      for (const k of pk) { const v = r[k]; if (typeof v === 'string' && v.trim()) return v.trim() }
      const ck = ['paths', 'files', 'data', 'result', 'list', 'selected']
      for (const c of ck) { const v2 = r[c]; if (v2 != null) { const pb = pickResultToPath(v2); if (pb) return pb } }
      return ''
    }
    return ''
  }

  // 飞牛文件选择框（原 setLibBrowseBtn onclick js:3321-3344 照抄）
  async function browseLibrary() {
    if (browseBusy.value) return
    browseBusy.value = true
    setStatus('正在打开飞牛文件选择框...')
    try {
      const sdk = await getTrimSDK()
      // disabledPaths: [] —— 关键：SDK pickSharedFile 内部会用 fileAuthorization/prepare 返回的
      // 已授权路径作为 disabledPaths 传给宿主选择框，导致之前选过的目录变灰、无法再次选择。
      // 显式传空数组覆盖它（SDK 里是 `n.disabledPaths ?? c.disabledPaths`）。
      const opts = { directory: true, title: '选择音乐库目录', multiple: false, disabledPaths: [] }
      let pickPromise = sdk.pickSharedFile ? sdk.pickSharedFile(opts) : sdk.pickFile(opts)
      pickPromise = await pickPromise.catch((e1) => {
        const m1 = (e1 && e1.message) ? String(e1.message) : String(e1)
        if (m1 === 'cancel' || m1 === 'Cancelled' || !sdk.pickFile) throw e1
        return sdk.pickFile(opts) // 授权选择框不可用时退回普通文件选择框
      })
      const p = pickResultToPath(pickPromise)
      if (!p) {
        let raw = ''
        try { raw = JSON.stringify(pickPromise) } catch { raw = String(pickPromise) }
        if (!raw || raw === 'null' || raw === '[]' || raw === '{}' || raw === '""') {
          setStatus('已取消选择')
        } else {
          setStatus('选择框返回值未识别，请手动填写路径。原始返回: ' + raw.slice(0, 160))
        }
        return
      }
      libPath.value = p
      await applyLibraryPath(p, '音乐库目录已更新: ' + p)
    } catch (e) {
      const msg = String((e && e.message) || e)
      if (msg === 'cancel' || msg === 'Cancelled') { setStatus('已取消选择'); return }
      setStatus('文件选择失败: ' + msg)
      showToast('打开飞牛文件选择框失败: ' + msg)
    } finally {
      browseBusy.value = false
    }
  }

  // ---- 授权检测（原 checkPerm js:3346-3360 照抄）----
  async function checkPerm() {
    if (permChecking.value) return
    permChecking.value = true
    libStatusClass.value = 'scrape-hint muted'
    libStatusMsg.value = '正在检测目录授权...'
    try {
      const j = await json(await api('/api/permissionProblems'))
      const roots = j.roots || []
      const probs = j.problems || []
      const unreadable = j.unreadable_files || 0
      const unwritable = j.unwritable_files || 0
      const checked = j.total_files || 0
      const rootBad = roots.some((r) => !r.readable || !r.writable)
      let msg, cls = 'scrape-hint warn', ico = ''
      if (!roots.length) msg = '尚未设置音乐库目录'
      else if (!probs.length && !unreadable && !unwritable && !rootBad) {
        msg = '授权正常：已检查 ' + checked + ' 首歌曲，全部可读写'
        cls = 'scrape-hint ok'
        ico = '✓ '
      } else {
        msg = '发现授权问题：不可读 ' + unreadable + ' 个、不可写 ' + unwritable + ' 个文件，请在飞牛系统的目录权限设置中为本应用授权'
      }
      libStatusMsg.value = ico + msg
      libStatusClass.value = cls
    } catch (e) {
      libStatusClass.value = 'scrape-hint warn'
      libStatusMsg.value = '授权检测失败: ' + String((e && e.message) || e)
    } finally {
      permChecking.value = false
    }
  }

  return {
    settingsOpen, settingsLoading, settingsError, settings, fnConfig, activeTab,
    providers, weights, bitrate, dupPriority, lowQualityFilters, retentionDays, libPath,
    acoustIDKey, acoustIDApplyURL, acoustIDStatus, acoustIDTestBusy, acoustIDTestTone,
    scrapeStatus, audioStatus, lowQualityStatus, histStatus, fnStatusMsg, libStatusMsg, libStatusClass,
    fnLoggingIn, libApplying, permChecking, browseBusy, fnUser, fnPass,
    availableProviders, bitrateOptions, dupPriorityOptions, dupPriorityLabels,
    lowQualityOptions, lowQualityDefaults, lowQualityQualityOptions, lowQualityVersionOptions,
    retentionOptions, weightSum, dupPriorityDesc, RETENTION_LABELS,
    open, close, retry, ensureLoaded,
    scheduleScrapeSave, scheduleAudioSave, scheduleLowQualitySave, scheduleHistSave,
    scheduleAcoustIDSave, openAcoustIDApply, testAcoustIDConnectivity,
    fnLogin, scheduleLibApply, flushLibApply, browseLibrary, checkPerm,
    getTrimSDK,
  }
})