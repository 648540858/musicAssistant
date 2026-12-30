// 曲库歌曲列表 store（原 loadSongsPage/reloadSongs/ensureLoaded js:3962-4085 移植）。
// GET /api/songs 返回数组（不是 {songs:[]}），总数在响应头 X-Total-Count；pageSize=200 无限滚动。
import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, json } from '../api/client.js'
import { setStatus } from '../composables/useToast.js'
import { useFolderStore } from './folders.js'

const PAGE_SIZE = 200
const LIST_FETCH_TIMEOUT_MS = 20000

// 带超时的 JSON 请求：避免网络连接被其它请求占满时 listLoading 永远为 true。
async function fetchJsonWithTimeout(url, timeoutMs = LIST_FETCH_TIMEOUT_MS) {
  const ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null
  let timer = null
  if (ctrl) timer = setTimeout(() => ctrl.abort(), timeoutMs)
  try {
    const r = await api(url, ctrl ? { signal: ctrl.signal } : {})
    const tc = parseInt(r.headers.get('X-Total-Count') || '0', 10)
    const data = await json(r)
    return { response: r, total: tc, data }
  } catch (e) {
    if (e && (e.name === 'AbortError' || /aborted/i.test(String(e.message || '')))) {
      throw new Error('请求超时')
    }
    throw e
  } finally {
    if (timer) clearTimeout(timer)
  }
}

export const useSongsStore = defineStore('songs', () => {
  const songs = ref([])
  const totalCount = ref(0)
  const loadedCount = ref(0)
  const listLoading = ref(false)
  const listSeq = ref(0) // 防陈旧：每次重载递增，在途响应 seq 不匹配则丢弃
  const query = ref('')
  const sort = ref({ field: 'title', dir: 'asc' }) // 原 sortState() 默认值
  const filter = ref('')
  const artistKey = ref('') // 歌手筛选（侧栏域后续移植，先由 chip 清除）
  const selectedPath = ref('')
  const visiblePaths = ref([])
  const scrollSelected = ref(false) // 选中后是否需要 scrollIntoView（SongCardList 消费后清除）
  const loadError = ref('')
  const songCache = ref({}) // 原 songCache（js:2053）：path→歌曲对象，仅由 /api/song 响应填充（编辑/播放器/删除复用）

  // 参数构造照抄 loadSongsPage：q trim 后非空才加；sort/dir 总是带；filter/folder 非空才加
  function buildArgs(offset) {
    const args = []
    const q = String(query.value || '').trim()
    if (q) args.push('q=' + encodeURIComponent(q))
    if (artistKey.value) args.push('artist=' + encodeURIComponent(artistKey.value))
    args.push('sort=' + encodeURIComponent(sort.value.field))
    args.push('dir=' + encodeURIComponent(sort.value.dir))
    if (filter.value) args.push('filter=' + encodeURIComponent(filter.value))
    const folderFilter = useFolderStore().filter
    if (folderFilter) args.push('folder=' + encodeURIComponent(folderFilter))
    args.push('limit=' + PAGE_SIZE)
    args.push('offset=' + offset)
    return args.join('&')
  }

  function hasSong(path) {
    return songs.value.some((s) => s.path === path)
  }

  // fetchPage(append)：追加一页（append=true）或从 offset=0 重载（false）。
  // 照抄原实现语义：seq 防陈旧、listLoading 锁、X-Total-Count 取总数、setStatus 文案。
  // 与原版差异：整表重载不先行清空列表，响应到达后原子替换为新第一页——
  // 防止在途卡片点击（播放/编辑）被重载吞掉（旧缺陷：点播放只刷新列表不播放）。
  async function fetchPage(append) {
    if (append && listLoading.value) return null
    if (!append) {
      listSeq.value++
      loadError.value = ''
    }
    const seq = listSeq.value
    const isReload = !append
    listLoading.value = true
    try {
      const res = await fetchJsonWithTimeout('/api/songs?' + buildArgs(append ? loadedCount.value : 0))
      const tc = res.total
      const rows = res.data
      if (seq !== listSeq.value) return null // 陈旧响应（期间发生了 reload）
      const list = Array.isArray(rows) ? rows : []
      if (!isNaN(tc)) totalCount.value = tc
      else if (isReload) totalCount.value = 0 // 照抄原重载语义：header 缺失时总数回落到已加载条数（下方 loadedCount 兜底）
      if (isReload) {
        // 整表重载：响应到达后整体替换（请求期间旧列表保持可见，卡片点击不被吞）
        songs.value = list
        visiblePaths.value = []
        for (const s of list) {
          if (s.path) {
            visiblePaths.value.push(s.path)
            songCache.value[s.path] = s // 照抄 web.go:4010：列表渲染循环填充 songCache（编辑/播放器/删除复用）
          }
        }
        loadedCount.value = list.length
      } else {
        for (const s of list) {
          songs.value.push(s)
          if (s.path) {
            visiblePaths.value.push(s.path)
            songCache.value[s.path] = s // 照抄 web.go:4010：列表渲染循环填充 songCache（编辑/播放器/删除复用）
          }
        }
        loadedCount.value += list.length
      }
      if (loadedCount.value > totalCount.value) totalCount.value = loadedCount.value
      listLoading.value = false
      if (loadedCount.value >= totalCount.value) setStatus('共 ' + totalCount.value + ' 首')
      else setStatus('已显示 ' + loadedCount.value + ' / 共 ' + totalCount.value + ' 首')
      return { rows: list }
    } catch (e) {
      if (seq !== listSeq.value) return null
      listLoading.value = false
      loadError.value = String((e && e.message) || e)
      setStatus('加载歌曲列表失败: ' + loadError.value)
      return null
    } finally {
      // 兜底：只有当前请求仍是最新请求时才清理 loading，防止陈旧请求误清新请求的状态
      if (seq === listSeq.value) listLoading.value = false
    }
  }

  async function loadPage() {
    return fetchPage(true)
  }

  async function loadMore() {
    return fetchPage(true)
  }

  // reload()：搜索/筛选/排序变化时从 offset=0 重载。
  // 若当前歌曲存在且在新结果集中仍可见，保持选中（原 reloadSongs(focusPath) 语义；
  // 原 ensureLoaded 的 keepLoaded 细节简化为"加载到歌曲可见或曲库耗尽为止"）。
  async function reload() {
    const focusPath = selectedPath.value || ''
    if (!focusPath) {
      try { window.scrollTo(0, 0) } catch (e) {}
    }
    const res = await fetchPage(false)
    if (!res || !focusPath) return
    // 定位当前歌曲在新列表中的位置：/api/songOffset 未找到 → offset=-1 → 放弃选中
    const args = ['path=' + encodeURIComponent(focusPath), 'sort=' + encodeURIComponent(sort.value.field), 'dir=' + encodeURIComponent(sort.value.dir)]
    const q = String(query.value || '').trim()
    if (q) args.push('q=' + encodeURIComponent(q))
    if (artistKey.value) args.push('artist=' + encodeURIComponent(artistKey.value))
    if (filter.value) args.push('filter=' + encodeURIComponent(filter.value))
    const folderFilter = useFolderStore().filter
    if (folderFilter) args.push('folder=' + encodeURIComponent(folderFilter))
    try {
      const j = (await fetchJsonWithTimeout('/api/songOffset?' + args.join('&'))).data
      if (typeof j.offset !== 'number' || j.offset < 0) {
        selectedPath.value = ''
        return
      }
      if (typeof j.total === 'number' && j.total > 0) totalCount.value = j.total
      let guard = 0
      while (!hasSong(focusPath) && loadedCount.value < totalCount.value && guard++ < 100) {
        const next = await fetchPage(true)
        if (!next) break
      }
      if (hasSong(focusPath)) {
        selectedPath.value = focusPath
        scrollSelected.value = true
      } else {
        selectedPath.value = ''
      }
    } catch (e) {
      // 定位失败：保持当前列表与选中状态
    }
  }

  function selectSong(path, scrollIntoView) {
    const p = String(path || '')
    selectedPath.value = p || ''
    scrollSelected.value = !!(scrollIntoView && selectedPath.value)
  }

  function cacheSong(path, song) {
    if (path && song) songCache.value[path] = song
  }
  function getCachedSong(path) {
    return songCache.value[String(path || '')] || null
  }

  // updateCardFromSong（js:4440）等价：更新缓存 + 替换数组条目（Vue 响应式驱动卡片重渲染）
  function updateSong(s) {
    if (!s || !s.path) return
    songCache.value[s.path] = s
    const i = songs.value.findIndex((x) => x.path === s.path)
    if (i >= 0) songs.value.splice(i, 1, s)
  }

  // applyDeletedPaths（js:7360）等价：从列表/可见路径/缓存移除
  function removeSongs(paths) {
    const del = {}
    for (const p of (paths || [])) { if (p) del[p] = true }
    const keys = Object.keys(del)
    songs.value = songs.value.filter((x) => !del[x.path])
    visiblePaths.value = visiblePaths.value.filter((p) => !del[p])
    for (const p of keys) { delete songCache.value[p] }
    totalCount.value = Math.max(0, totalCount.value - keys.length)
    loadedCount.value = Math.max(0, loadedCount.value - keys.length)
    if (del[selectedPath.value]) { selectedPath.value = ''; scrollSelected.value = false }
  }

  // getNeighborPath（js:5041）照抄：按 visiblePaths 顺序取相邻歌曲
  function getNeighborPath(path, delta) {
    const vp = visiblePaths.value
    if (!vp.length) return null
    const idx = vp.indexOf(path)
    if (idx < 0) return null
    const n = idx + delta
    if (n < 0 || n >= vp.length) return null
    return vp[n]
  }

  // pickSelectionBeforeDelete（js:4412）照抄：删除前选中的替代焦点
  function pickSelectionBeforeDelete(paths) {
    const del = {}
    for (const p of (paths || [])) { if (p) del[p] = true }
    const vp = visiblePaths.value
    if (vp.length) {
      let idx = -1
      for (let k = 0; k < vp.length; k++) { if (del[vp[k]]) { idx = k; break } }
      if (idx >= 0) {
        for (let a = idx - 1; a >= 0; a--) { if (!del[vp[a]]) return vp[a] }
        for (let b = idx + 1; b < vp.length; b++) { if (!del[vp[b]]) return vp[b] }
      }
    }
    return selectedPath.value || ''
  }

  // 原 load()（js:3552）还初始化歌手侧栏与飞牛音乐状态；那些域本阶段未移植，只重载歌曲列表。
  function load() {
    return reload()
  }

  return {
    songs, totalCount, loadedCount, listLoading, listSeq,
    query, sort, filter, artistKey, selectedPath, visiblePaths,
    scrollSelected, loadError,
    loadPage, loadMore, reload, selectSong, load, hasSong,
    songCache, cacheSong, getCachedSong, updateSong, removeSongs,
    getNeighborPath, pickSelectionBeforeDelete,
  }
})
