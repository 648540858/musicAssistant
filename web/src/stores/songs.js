// 曲库歌曲列表 store（原 loadSongsPage/reloadSongs/ensureLoaded js:3962-4085 移植）。
// GET /api/songs 返回数组（不是 {songs:[]}），总数在响应头 X-Total-Count；pageSize=200 无限滚动。
import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, json } from '../api/client.js'
import { setStatus } from '../composables/useToast.js'

const PAGE_SIZE = 200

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

  // 参数构造照抄 loadSongsPage：q trim 后非空才加；sort/dir 总是带；filter/folder 非空才加
  function buildArgs(offset) {
    const args = []
    const q = String(query.value || '').trim()
    if (q) args.push('q=' + encodeURIComponent(q))
    if (artistKey.value) args.push('artist=' + encodeURIComponent(artistKey.value))
    args.push('sort=' + encodeURIComponent(sort.value.field))
    args.push('dir=' + encodeURIComponent(sort.value.dir))
    if (filter.value) args.push('filter=' + encodeURIComponent(filter.value))
    args.push('limit=' + PAGE_SIZE)
    args.push('offset=' + offset)
    return args.join('&')
  }

  function hasSong(path) {
    return songs.value.some((s) => s.path === path)
  }

  // fetchPage(append)：追加一页（append=true）或从 offset=0 重载（false）。
  // 照抄原实现语义：seq 防陈旧、listLoading 锁、X-Total-Count 取总数、setStatus 文案。
  async function fetchPage(append) {
    if (append && listLoading.value) return null
    if (!append) {
      listSeq.value++
      songs.value = []
      visiblePaths.value = []
      loadedCount.value = 0
      totalCount.value = 0
      loadError.value = ''
    }
    const seq = listSeq.value
    listLoading.value = true
    try {
      const r = await api('/api/songs?' + buildArgs(append ? loadedCount.value : 0))
      const tc = parseInt(r.headers.get('X-Total-Count') || '0', 10)
      const rows = await json(r)
      if (seq !== listSeq.value) return null // 陈旧响应（期间发生了 reload）
      const list = Array.isArray(rows) ? rows : []
      if (!isNaN(tc)) totalCount.value = tc
      for (const s of list) {
        songs.value.push(s)
        if (s.path) visiblePaths.value.push(s.path)
      }
      loadedCount.value += list.length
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
    try {
      const j = await json(await api('/api/songOffset?' + args.join('&')))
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

  // 原 load()（js:3552）还初始化歌手侧栏与飞牛音乐状态；那些域本阶段未移植，只重载歌曲列表。
  function load() {
    return reload()
  }

  return {
    songs, totalCount, loadedCount, listLoading, listSeq,
    query, sort, filter, artistKey, selectedPath, visiblePaths,
    scrollSelected, loadError,
    loadPage, loadMore, reload, selectSong, load, hasSong,
  }
})
