// 飞牛音乐 store（原 web.go fnStatus/fnFavItems/fnPlaylistsCache 等 js:2347-2365 +
// loadFnMusicState/toggleFnFavorite/fnAddPathToPlaylist/fnCreatePlaylist js:2692-2780 +
// renderFnMusicManager/renderFnRightPane/renderFnSplitList js:2436-3017 移植）。
// 分栏管理器：左侧收藏置顶+歌单列表，右侧选中项歌曲列表（分页+搜索）。

import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json, base } from '../api/client.js'
import { showToast as toastShow } from '../composables/useToast.js'
import { appConfirm, appAlert } from '../composables/useDialog.js'
import { fmtBytes, fmtAudioTime } from '../utils/format.js'

export const FN_PAGE_SIZE = 50

// fnApiJson（原 js:2671-2677 照抄）：api() 返回 Response，这里统一解析+错误抛出
async function fnApiJson(path, opts) {
  const r = await api(path, opts || {})
  let j = {}
  let parseErr = null
  try { j = await json(r) } catch (e) { parseErr = e; j = {} }
  if (!r.ok) throw new Error((j && j.error) || (parseErr && parseErr.message) || ('HTTP ' + r.status))
  return j || {}
}

// fnPathKey（原 js:2640 照抄）：路径归一化（多斜杠折叠）
export function fnPathKey(p) {
  p = String(p || '')
  if (!p) return ''
  return p.replace(/\/+/g, '/')
}

// fnTrackPlayPath（原 js:2366 照抄）
export function fnTrackPlayPath(t) { return String((t && (t.localPath || t.path)) || '') }

// fnCoverUrl（原 js:2647-2651 照抄）
export function fnCoverUrl(coverId, size) {
  if (!coverId) return ''
  return base + '/api/fnmusic/cover?coverId=' + encodeURIComponent(coverId) + '&size=' + encodeURIComponent(String(size || 160))
}

// fnDateStamp（原 js:2788-2792 照抄）
export function fnDateStamp() {
  const d = new Date()
  const p = (n) => (n < 10 ? '0' : '') + n
  return '' + d.getFullYear() + p(d.getMonth() + 1) + p(d.getDate()) + '-' + p(d.getHours()) + p(d.getMinutes())
}

// fnDownloadJson（原 js:2794-2800 照抄）
export function fnDownloadJson(filename, data) {
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url; a.download = filename
  document.body.appendChild(a)
  try { a.click() } catch { /* noop */ }
  setTimeout(() => { try { document.body.removeChild(a); URL.revokeObjectURL(url) } catch { /* noop */ } }, 1500)
}

// fnFilterTracks（原 js:2395-2403 照抄）：标题/歌手/专辑 小写包含匹配
export function fnFilterTracks(items, query) {
  const q = String(query || '').trim().toLowerCase()
  if (!q) return items
  const out = []
  for (const t of items) {
    const tt = t || {}
    const hay = (String(tt.title || '') + ' ' + String(tt.artist || '') + ' ' + String(tt.album || '')).toLowerCase()
    if (hay.indexOf(q) >= 0) out.push(t)
  }
  return out
}

export const useFnMusicStore = defineStore('fnmusic', () => {
  // ---- 连接状态 ----
  const fnStatus = ref({ configured: false }) // 原 fnStatus
  const fnFavPaths = ref({}) // 原 fnFavPaths：fnPathKey→trackGuid
  const fnFavItems = ref([]) // 原 fnFavItems
  const fnFavBusy = ref({}) // 原 fnFavBusy：path 级操作锁
  const fnPlaylistsCache = ref([]) // 原 fnPlaylistsCache

  // ---- 分栏选中项 ----
  const fnSelKind = ref('fav') // 'fav' | 'pl'
  const fnSelGuid = ref('')
  const fnPlDetailInfo = ref({}) // 当前歌单信息
  const fnPlDetailTracks = ref([]) // 当前歌单歌曲
  const fnPlDetailGuid = ref('')

  // ---- 搜索/分页 ----
  const fnPlQuery = ref('') // 歌单名称搜索
  const fnFavQuery = ref('') // 收藏搜索
  const fnFavPage = ref(0)
  const fnPlDetailQuery = ref('') // 歌单内搜索
  const fnPlDetailPage = ref(0)

  // ---- 管理器弹窗 ----
  const managerOpen = ref(false)
  const managerLoading = ref(false)
  const managerError = ref('')
  const fnTracksLoading = ref(false) // 歌单歌曲加载中
  const fnRowBusy = ref({}) // 行级移出操作锁（trackGuid 或 fav path）
  const createPlBusy = ref(false)
  const deletePlBusy = ref(false)
  const plImportBusy = ref(false)
  const favImportBusy = ref(false)
  const importBusy = computed(() => plImportBusy.value || favImportBusy.value)
  const exportBusy = ref('') // '' | 'all' | 'fav' | 'pl'
  const clearFavBusy = ref(false)

  // ---- 配置弹窗 ----
  const configOpen = ref(false)
  const configLoading = ref(false)
  const configError = ref('')
  const configUser = ref('')
  const configPass = ref('')
  const configUrl = ref('')
  const configHasPassword = ref(false)
  const configLastError = ref('')
  const configHint = ref('')
  const configLoggingIn = ref(false)

  // ---- 导入进度（原 fnStartImportProgress 轮询）----
  const importProgVisible = ref(false)
  const importProgLabel = ref('')
  const importProgPct = ref(0)
  const importProgInfo = ref('准备中...')
  const plBackupMsg = ref('')
  const favBackupMsg = ref('')

  // ---- 派生 ----
  const isFavorite = computed(() => (p) => !!fnFavPaths.value[fnPathKey(p)])
  const splitList = computed(() => {
    const q = String(fnPlQuery.value || '').trim().toLowerCase()
    const items = []
    items.push({ kind: 'fav', name: '收藏', count: fnFavItems.value.length })
    for (const pl of fnPlaylistsCache.value) {
      const p = pl || {}
      if (q && String(p.name || '').toLowerCase().indexOf(q) < 0) continue
      items.push({ kind: 'pl', guid: String(p.guid || ''), name: String(p.name || '未命名歌单'), count: Number(p.trackCount || 0) })
    }
    return items
  })
  const rightItems = computed(() => {
    const isFav = fnSelKind.value === 'fav'
    const items = isFav ? fnFilterTracks(fnFavItems.value, fnFavQuery.value) : fnFilterTracks(fnPlDetailTracks.value, fnPlDetailQuery.value)
    return items
  })
  const rightTotal = computed(() => rightItems.value.length)
  const rightPages = computed(() => Math.max(1, Math.ceil(rightTotal.value / FN_PAGE_SIZE)))
  // 滚动提前加载：窗口从 FN_PAGE_SIZE 起，滚近底部时 fnShowMore() 增量扩展；
  // 搜索/切换选中项时由组件重置回首页窗口。
  const rightShown = ref(0)
  const rightPageRows = computed(() => {
    const n = Math.min(Math.max(rightShown.value || FN_PAGE_SIZE, 0), rightTotal.value)
    return rightItems.value.slice(0, n)
  })
  function resetRightShown() {
    rightShown.value = 0 // 0 表示按 FN_PAGE_SIZE 首页窗口
  }
  function fnShowMore() {
    if (rightShown.value < rightTotal.value) {
      rightShown.value = Math.min(rightShown.value + FN_PAGE_SIZE, rightTotal.value)
    }
  }
  const rightMeta = computed(() => {
    const isFav = fnSelKind.value === 'fav'
    const query = isFav ? fnFavQuery.value : fnPlDetailQuery.value
    const total = rightTotal.value
    const all = isFav ? fnFavItems.value.length : fnPlDetailTracks.value.length
    if (isFav) return (query && total < all) ? ('匹配 ' + total + ' 首收藏') : ('共 ' + total + ' 首收藏')
    return (query && total < all) ? ('匹配 ' + total + ' 首歌曲') : (String(fnPlDetailTracks.value.length) + ' 首歌曲')
  })

  // ---- 状态加载（原 loadFnMusicState js:2692-2722 照抄）----
  async function loadState(force) {
    try {
      const st = await fnApiJson('/api/fnmusic/status')
      fnStatus.value = st || { configured: false }
      if (!fnStatus.value.configured) {
        fnFavPaths.value = {}
        fnFavItems.value = []
        syncBodyFnReady()
        return null
      }
      const j = await fnApiJson('/api/fnmusic/favorites' + (force ? '?refresh=1' : ''))
      const paths = {}
      const bp = j.byPath || {}
      for (const k of Object.keys(bp)) paths[fnPathKey(k)] = bp[k]
      fnFavPaths.value = paths
      fnFavItems.value = (j && j.items) || []
      fnStatus.value.logged_in = !!j.logged_in
      fnStatus.value.error = ''
      syncBodyFnReady()
      return j
    } catch (e) {
      fnStatus.value.error = String((e && e.message) || e)
      fnFavItems.value = []
      syncBodyFnReady()
      return { error: fnStatus.value.error }
    }
  }

  function syncBodyFnReady() {
    document.body.classList.toggle('fn-ready', !!fnStatus.value.configured)
  }

  // ---- 收藏切换（原 toggleFnFavorite js:2724-2740 照抄：乐观更新+锁+回滚）----
  async function toggleFavorite(p) {
    if (!p) return
    if (!fnStatus.value.configured) { openConfig(); return }
    if (fnFavBusy.value[p]) return
    const on = !isFavorite.value(p)
    const oldVal = fnFavPaths.value[fnPathKey(p)]
    fnFavBusy.value[p] = true
    setFavoriteLocal(p, on, on ? '1' : oldVal)
    try {
      const j = await fnApiJson(on ? '/api/fnmusic/favorites/add' : '/api/fnmusic/favorites/remove', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ path: p }),
      })
      setFavoriteLocal(p, on, j.trackGuid || '1')
      toastShow(on ? '已收藏到飞牛音乐' : '已取消飞牛收藏')
    } catch (e) {
      setFavoriteLocal(p, !on)
      toastShow((on ? '收藏失败: ' : '取消收藏失败: ') + String((e && e.message) || e))
    } finally {
      delete fnFavBusy.value[p]
    }
  }

  function setFavoriteLocal(p, on, guid) {
    const k = fnPathKey(p)
    if (!k) return
    if (on) fnFavPaths.value[k] = guid || '1'
    else delete fnFavPaths.value[k]
    syncBodyFnReady()
  }

  // ---- 歌单操作 ----
  async function loadPlaylists(refresh) {
    const j = await fnApiJson('/api/fnmusic/playlists' + (refresh ? '?refresh=1' : ''))
    fnPlaylistsCache.value = (j && j.playlists) || []
    return j
  }

  async function addToPlaylist(guid, p) {
    try {
      const j = await fnApiJson('/api/fnmusic/playlists/tracks/add', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ guid, paths: [p] }),
      })
      let msg = '已添加到飞牛歌单'
      if (j && j.unmatched && j.unmatched.length) msg = '已添加，但有 ' + j.unmatched.length + ' 首未匹配'
      toastShow(msg)
      return true
    } catch (e) {
      toastShow('添加到歌单失败: ' + String((e && e.message) || e))
      return false
    }
  }

  async function createPlaylist(name, addPath) {
    name = String(name || '').trim()
    if (!name) { toastShow('请输入歌单名称'); return null }
    if (createPlBusy.value) return null
    createPlBusy.value = true
    try {
      await fnApiJson('/api/fnmusic/playlists/create', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name }),
      })
      toastShow('歌单已创建')
      const j = await fnApiJson('/api/fnmusic/playlists?refresh=1')
      const pls = (j && j.playlists) || []
      fnPlaylistsCache.value = pls
      if (addPath) {
        let found = null
        for (let i = pls.length - 1; i >= 0; i--) { if (pls[i] && pls[i].name === name) { found = pls[i]; break } }
        if (found) await addToPlaylist(found.guid, addPath)
      }
      return pls
    } catch (e) {
      toastShow('新建歌单失败: ' + String((e && e.message) || e))
      return null
    } finally {
      createPlBusy.value = false
    }
  }

  async function deletePlaylist(guid, name) {
    if (deletePlBusy.value) return
    deletePlBusy.value = true
    try {
      await fnApiJson('/api/fnmusic/playlists/delete', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ guid }),
      })
      toastShow('歌单已删除')
      await reloadManager()
    } catch (e) {
      toastShow('删除歌单失败: ' + String((e && e.message) || e))
    } finally {
      deletePlBusy.value = false
    }
  }

  // ---- 选中项（原 fnSelectFnItem js:2601-2623 照抄）----
  function selectItem(kind, guid) {
    fnSelKind.value = (kind === 'pl') ? 'pl' : 'fav'
    fnSelGuid.value = (fnSelKind.value === 'pl') ? String(guid || '') : ''
    fnPlDetailGuid.value = fnSelGuid.value
    if (fnSelKind.value === 'pl') {
      fnPlDetailQuery.value = ''
      fnPlDetailPage.value = 0
      resetRightShown()
      const found = fnPlaylistsCache.value.find((pl) => String((pl || {}).guid || '') === fnSelGuid.value)
      if (found) fnPlDetailInfo.value = found
    } else {
      fnPlDetailInfo.value = {}
    }
    if (fnSelKind.value === 'fav') renderRightPane()
    else loadPlaylistTracks(fnSelGuid.value)
    resetRightShown()
  }

  // ---- 歌单歌曲加载（原 fnLoadSelectedPlaylistTracks js:2543-2561：序号丢弃过期响应）----
  async function loadPlaylistTracks(guid) {
    if (!guid) { fnPlDetailTracks.value = []; renderRightPane(); return }
    fnTracksLoading.value = true
    try {
      const j = await fnApiJson('/api/fnmusic/playlists/tracks?guid=' + encodeURIComponent(guid))
      if (fnSelKind.value !== 'pl' || fnSelGuid.value !== guid) return // 选择已切换，丢弃过期响应
      fnPlDetailInfo.value = j.playlist || fnPlDetailInfo.value
      fnPlDetailTracks.value = (j && j.tracks) || []
      renderRightPane()
    } catch (e) {
      if (fnSelKind.value !== 'pl' || fnSelGuid.value !== guid) return
      managerError.value = '加载歌单歌曲失败: ' + String((e && e.message) || e)
    } finally {
      fnTracksLoading.value = false
    }
  }

  function renderRightPane() { /* Vue 响应式：rightItems/rightPageRows 自动更新；此函数保留用于语义对照 */ }

  // ---- 管理器重载（原 fnReloadFnMusicManager js:2925-2932）----
  async function reloadManager() {
    if (managerLoading.value) return
    managerOpen.value = true
    managerLoading.value = true
    managerError.value = ''
    try {
      await Promise.all([loadPlaylists(true), loadState(true)])
    } catch (e) {
      managerError.value = '加载飞牛音乐失败: ' + String((e && e.message) || e)
    } finally {
      managerLoading.value = false
    }
  }

  // ---- 打开入口（原 openFnMusicView js:3061-3067）----
  async function openView() {
    managerOpen.value = true
    managerLoading.value = true
    managerError.value = ''
    await loadState(false)
    managerLoading.value = false
    if (!fnStatus.value.configured) { openConfig(); return }
    await reloadManager()
  }

  // ---- 配置弹窗（原 openFnConfigModal js:3018-3059）----
  async function openConfig() {
    configOpen.value = true
    configLoading.value = true
    configError.value = ''
    try {
      const cfg = await fnApiJson('/api/fnmusic/config')
      configUser.value = String(cfg.username || '')
      configPass.value = ''
      configUrl.value = String(cfg.url || '当前服务器')
      configHasPassword.value = !!cfg.has_password
      configLastError.value = String(cfg.error || '')
      configHint.value = ''
    } catch (e) {
      configError.value = '加载配置失败: ' + String((e && e.message) || e)
    } finally {
      configLoading.value = false
    }
  }

  async function configLogin() {
    if (configLoggingIn.value) return
    const user = String(configUser.value || '').trim()
    if (!user) { toastShow('请输入账号'); return }
    configLoggingIn.value = true
    configHint.value = '正在登录...'
    try {
      const j = await fnApiJson('/api/fnmusic/config', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: user, password: configPass.value }),
      })
      if (!j.ok) {
        const msg = (j && j.error) || '登录失败'
        configHint.value = msg
        toastShow('飞牛音乐登录失败: ' + msg)
        return
      }
      toastShow('飞牛音乐登录成功')
      await loadState(true)
      await reloadManager()
    } catch (e) {
      const msg = String((e && e.message) || e)
      configHint.value = msg
      toastShow('保存配置失败: ' + msg)
    } finally {
      configLoggingIn.value = false
    }
  }

  // ---- 导入进度轮询：后端异步启动导入，前端 250ms 轮询进度并在 done 后读取结果 ----
  function beginImportProgress(kind, label) {
    importProgVisible.value = true
    importProgLabel.value = label
    importProgPct.value = 0
    importProgInfo.value = label
  }
  function updateImportBar(st) {
    const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round(st.processed * 100 / st.total))) : 0
    importProgPct.value = pct
    let txt = '已处理 ' + st.processed + ' / ' + st.total
    if (st.errors) txt += '，失败 ' + st.errors
    if (st.current) txt += ' · ' + st.current
    importProgInfo.value = txt
  }
  async function waitImportProgress(kind) {
    for (;;) {
      let st = null
      try {
        st = await json(await api('/api/fnmusic/import/progress?kind=' + encodeURIComponent(kind)))
      } catch {
        await new Promise((r) => setTimeout(r, 600))
        continue
      }
      if (st && (st.running || st.done)) updateImportBar(st)
      if (st && st.done) return st
      await new Promise((r) => setTimeout(r, 250))
    }
  }
  function stopImportProgress() {
    importProgVisible.value = false
  }

  // ---- 导入/导出（原 js:2843-2932 照抄）----
  async function importPlaylistsText(text) {
    if (importBusy.value) return
    plImportBusy.value = true
    plBackupMsg.value = '正在导入歌单备份...'
    beginImportProgress('playlists', '正在导入歌单备份...')
    try {
      await fnApiJson('/api/fnmusic/playlists/import', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: text })
      const st = await waitImportProgress('playlists')
      stopImportProgress()
      if (st.error) throw new Error(st.error)
      const j = st.result || {}
      let msg = '导入完成：新建 ' + (j.playlists_created || 0) + ' 个歌单，添加 ' + (j.tracks_added || 0) + ' 首歌曲'
      const un = j.tracks_unmatched || []
      const errs = j.errors || []
      if (un.length) msg += '，未匹配 ' + un.length + ' 首'
      if (errs.length) msg += '，失败 ' + errs.length + ' 项'
      plBackupMsg.value = msg
      toastShow(msg)
      await reloadManager()
    } catch (e) {
      stopImportProgress()
      const msg = String((e && e.message) || e)
      plBackupMsg.value = '导入歌单失败: ' + msg
      toastShow('导入歌单失败: ' + msg)
    } finally {
      plImportBusy.value = false
    }
  }

  async function importFavoritesText(text) {
    if (importBusy.value) return
    favImportBusy.value = true
    favBackupMsg.value = '正在导入收藏备份...'
    beginImportProgress('favorites', '正在导入收藏备份...')
    try {
      await fnApiJson('/api/fnmusic/favorites/import', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: text })
      const st = await waitImportProgress('favorites')
      stopImportProgress()
      if (st.error) throw new Error(st.error)
      const j = st.result || {}
      let msg = '收藏导入完成：新增 ' + (j.added || 0) + ' 首'
      if (j.skipped_already) msg += '，已存在跳过 ' + j.skipped_already + ' 首'
      const un = j.unmatched || []
      const errs = j.errors || []
      if (un.length) msg += '，未匹配 ' + un.length + ' 首'
      if (errs.length) msg += '，失败 ' + errs.length + ' 项'
      favBackupMsg.value = msg
      toastShow(msg)
      await reloadManager()
    } catch (e) {
      stopImportProgress()
      const msg = String((e && e.message) || e)
      favBackupMsg.value = '导入失败: ' + msg
      toastShow('导入收藏失败: ' + msg)
    } finally {
      favImportBusy.value = false
    }
  }

  async function exportPlaylistBackup(guid, name) {
    if (!guid || exportBusy.value) return
    exportBusy.value = 'pl'
    try {
      const j = await fnApiJson('/api/fnmusic/playlists/export?guid=' + encodeURIComponent(guid))
      const safe = String(name || 'playlist').replace(/[\\/:*?"<>|]/g, '_').replace(/\s+/g, '_').trim() || 'playlist'
      fnDownloadJson('fnmusic-playlist-' + safe + '-' + fnDateStamp() + '.json', j)
      toastShow('歌单《' + (name || '') + '》已导出')
    } catch (e) {
      toastShow('导出歌单失败: ' + String((e && e.message) || e))
    } finally {
      exportBusy.value = ''
    }
  }

  async function exportAllPlaylists() {
    if (exportBusy.value) return
    exportBusy.value = 'all'
    try {
      const j = await fnApiJson('/api/fnmusic/playlists/export')
      fnDownloadJson('fnmusic-playlists-backup-' + fnDateStamp() + '.json', j)
      toastShow('全部歌单已导出')
    } catch (e) {
      toastShow('导出歌单失败: ' + String((e && e.message) || e))
    } finally {
      exportBusy.value = ''
    }
  }

  async function exportFavoritesBackup() {
    if (exportBusy.value) return
    exportBusy.value = 'fav'
    try {
      const j = await fnApiJson('/api/fnmusic/favorites/export')
      fnDownloadJson('fnmusic-favorites-backup-' + fnDateStamp() + '.json', j)
      toastShow('收藏列表已导出')
    } catch (e) {
      toastShow('导出收藏列表失败: ' + String((e && e.message) || e))
    } finally {
      exportBusy.value = ''
    }
  }

  // ---- 播放全部（原 fnQueuePushFromTrack/fnPlayAllFromScope js:2405-2434 照抄）----
  function queuePushFromTrack(t) {
    const p = fnTrackPlayPath(t)
    if (!p) return false
    const ps = usePlayerStore()
    for (const it of ps.queue) { if (it.path === p) return true }
    const coverSrc = t.localHasCover
      ? (base + '/api/cover?path=' + encodeURIComponent(p) + '&t=' + encodeURIComponent(String(t.localUpdated || 0)))
      : ''
    ps.queueAdd({ path: p, title: t.title || '(无标题)', artist: t.artist || '未知歌手', album: t.album || '', duration: Number(t.duration) || 0, hasCover: !!t.localHasCover, coverSrc: coverSrc || null })
    return true
  }

  async function playAllFromScope(scope) {
    let items = null, label = ''
    if (scope === 'fav') { items = fnFilterTracks(fnFavItems.value, fnFavQuery.value); label = '收藏列表' }
    else if (scope === 'pl') { items = fnFilterTracks(fnPlDetailTracks.value, fnPlDetailQuery.value); label = '歌单《' + (fnPlDetailInfo.value.name || '') + '》' }
    if (!items || !items.length) { toastShow('列表中暂无歌曲'); return }
    let first = '', added = 0, skipped = 0
    for (const t of items) {
      const tt = t || {}
      if (!fnTrackPlayPath(tt)) { skipped++; continue }
      if (queuePushFromTrack(tt)) { added++; if (!first) first = fnTrackPlayPath(tt) }
    }
    if (!first) {
      toastShow(skipped ? ('无法播放：' + skipped + ' 首歌曲不在本地曲库中') : '列表中暂无歌曲')
      return
    }
    const ps = usePlayerStore()
    ps.openSong(first)
    let msg = label + ' 开始播放'
    if (added) msg += '，' + added + ' 首已加入右侧播放列表'
    if (skipped) msg += '，' + skipped + ' 首不在本地曲库，已跳过'
    toastShow(msg)
  }

  // ---- 歌单内移出 / 收藏移出（原 bindFnSectionDelegation js:2590-2638 照抄）----
  async function clearFavorites() {
    if (clearFavBusy.value) return
    if (!fnFavItems.value.length) { toastShow('收藏列表为空'); return }
    const ok = await appConfirm('确认清空全部飞牛音乐收藏？\n此操作会取消飞牛音乐账号中的全部收藏歌曲。', {
      title: '清空收藏',
      danger: true,
      okText: '清空',
    })
    if (!ok) return
    clearFavBusy.value = true
    try {
      const j = await fnApiJson('/api/fnmusic/favorites/clear', { method: 'POST' })
      const failed = Number(j.failed || 0)
      if (failed) {
        appAlert('已清空 ' + Number(j.cleared || 0) + ' 首，' + failed + ' 首失败。\n' + (j.errors || []).slice(0, 5).join('\n'), { title: '清空收藏结果' })
      } else {
        toastShow('已清空 ' + Number(j.cleared || 0) + ' 首飞牛音乐收藏')
      }
      fnFavQuery.value = ''
      fnFavPage.value = 0
      await reloadManager()
    } catch (e) {
      toastShow('清空收藏失败: ' + String((e && e.message) || e))
    } finally {
      clearFavBusy.value = false
    }
  }

  async function removeFavorite(trackGuid, title) {
    const key = 'fav:' + String(trackGuid || '')
    if (fnRowBusy.value[key]) return
    fnRowBusy.value[key] = true
    try {
      await fnApiJson('/api/fnmusic/favorites/remove', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ trackGuid }),
      })
      toastShow('已移出收藏')
      await reloadManager()
    } catch (e) {
      toastShow('移出收藏失败: ' + String((e && e.message) || e))
    } finally {
      delete fnRowBusy.value[key]
    }
  }

  async function removeFromPlaylist(trackGuid) {
    if (!fnPlDetailGuid.value) return
    const key = 'pl:' + String(trackGuid || '')
    if (fnRowBusy.value[key]) return
    fnRowBusy.value[key] = true
    try {
      await fnApiJson('/api/fnmusic/playlists/tracks/remove', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ guid: fnPlDetailGuid.value, trackGUIDs: [trackGuid] }),
      })
      toastShow('已从歌单移出')
      await loadPlaylistTracks(fnPlDetailGuid.value)
    } catch (e) {
      toastShow('移出失败: ' + String((e && e.message) || e))
    } finally {
      delete fnRowBusy.value[key]
    }
  }

  return {
    fnStatus, fnFavPaths, fnFavItems, fnFavBusy, fnPlaylistsCache,
    fnSelKind, fnSelGuid, fnPlDetailInfo, fnPlDetailTracks, fnPlDetailGuid,
    fnPlQuery, fnFavQuery, fnFavPage, fnPlDetailQuery, fnPlDetailPage,
    managerOpen, managerLoading, managerError, fnTracksLoading, fnRowBusy,
    createPlBusy, deletePlBusy, plImportBusy, favImportBusy, importBusy, exportBusy, clearFavBusy,
    configOpen, configLoading, configError, configUser, configPass, configUrl,
    configHasPassword, configLastError, configHint, configLoggingIn,
    importProgVisible, importProgLabel, importProgPct, importProgInfo, plBackupMsg, favBackupMsg,
    isFavorite, splitList, rightItems, rightTotal, rightPages, rightPageRows, rightMeta, rightShown, resetRightShown, fnShowMore, FN_PAGE_SIZE,
    loadState, toggleFavorite, loadPlaylists, addToPlaylist, createPlaylist, deletePlaylist, clearFavorites,
    selectItem, loadPlaylistTracks, reloadManager, openView, openConfig, configLogin,
    beginImportProgress, waitImportProgress, stopImportProgress,
    importPlaylistsText, importFavoritesText, exportPlaylistBackup, exportAllPlaylists, exportFavoritesBackup,
    playAllFromScope, removeFavorite, removeFromPlaylist, queuePushFromTrack,
    fnPathKey, fnTrackPlayPath, fnCoverUrl, fnDateStamp, fnDownloadJson, fnFilterTracks, fnApiJson,
    fmtBytes, fmtAudioTime,
  }
})

// 延迟导入播放器 store（避免循环依赖：player.js 也引用 fnmusic 的收藏状态）
import { usePlayerStore } from './player.js'