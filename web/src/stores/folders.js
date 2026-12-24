// 文件夹浏览侧栏 store（原 internal/app/web.go js:6651-6850 文件夹侧栏域移植）。
// 状态对照：open=folderSidebarOpen、currentPath=folderCurrentPath、filter=currentFolderFilter、
// navStack=folderNavStack（进入子目录/返回的导航栈）、reqSeq=folderReqSeq（防陈旧响应）、
// entries=folderEntries、total/totalDirs/totalFiles、hasMore=folderHasMore、
// loadingMore=folderLoadingMore、scrollPending=folderScrollPending；FOLDER_PAGE_SIZE=200。
// 原实现为滚动增量加载（js:7856 scroll 监听 + rAF + 600px 阈值），非轮询——不用 usePoll。
import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, json } from '../api/client.js'
import { setStatus } from '../composables/useToast.js'
import { useSongsStore } from './songs.js'
import { useArtistStore } from './artists.js'

export const FOLDER_PAGE_SIZE = 200 // 原 FOLDER_PAGE_SIZE（js:6664）

export const useFolderStore = defineStore('folders', () => {
  const open = ref(false) // folderSidebarOpen
  const currentPath = ref('') // folderCurrentPath
  const filter = ref('') // currentFolderFilter（主列表文件夹筛选）
  const navStack = ref([]) // folderNavStack：[{path, scrollTop}]
  const reqSeq = ref(0) // folderReqSeq：每次 loadPath 递增，陈旧响应丢弃
  const entries = ref([]) // folderEntries
  const total = ref(0) // folderTotal
  const totalDirs = ref(0) // folderTotalDirs
  const totalFiles = ref(0) // folderTotalFiles
  const hasMore = ref(false) // folderHasMore
  const loadingMore = ref(false) // folderLoadingMore
  const scrollPending = ref(false) // folderScrollPending（滚动 rAF 节流标记）
  const loading = ref(false) // 首屏加载中（原 loadingHtml('加载文件夹...') 注入）
  const listError = ref('') // 加载失败文案（原写入 #folderList 的 .warn div）
  const breadcrumbs = ref([]) // 原 renderFolderBreadcrumb(j.breadcrumbs)——未存变量，此处持久化供模板
  const restoreScrollTop = ref(null) // goBack 滚动还原值（组件消费后清空）

  let loadPathCursor = '' // folderLoadPath（js:6656）：loadMorePage 以其为准（无 UI 依赖，非响应式）
  let scrollUnbind = null

  // 原 filepathClean（js:6753）：去掉尾部 '/'（保留根 '/'）
  function filepathClean(p) {
    p = String(p || '')
    while (p.length > 1 && p.charAt(p.length - 1) === '/') p = p.slice(0, -1)
    return p
  }

  // 原 folderUrl（js:6708）
  function folderUrl(p, offset) {
    const q = 'offset=' + offset + '&limit=' + FOLDER_PAGE_SIZE
    return p ? '/api/folders?path=' + encodeURIComponent(p) + '&' + q : '/api/folders?' + q
  }

  // 原 toggleFolderSidebar（js:6675）：已打开则关闭；文件浏览与歌手列表互斥；
  // 打开时清空导航栈并从当前路径（或根）加载，不应用筛选（applyFilter=false）。
  function toggleSidebar() {
    if (open.value) {
      closeSidebar()
      return
    }
    const artists = useArtistStore() // 运行时解析，避免模块初始化期的相互依赖
    if (artists.open) artists.closeSidebar()
    open.value = true
    navStack.value = []
    loadPath(currentPath.value || '', false)
  }

  // 原 closeFolderSidebar（js:6687）：关闭即清空全部状态；若此前有筛选则重载主列表
  function closeSidebar() {
    open.value = false
    navStack.value = []
    reqSeq.value++
    entries.value = []
    hasMore.value = false
    loadingMore.value = false
    const hadFilter = !!filter.value
    filter.value = ''
    currentPath.value = ''
    if (hadFilter) useSongsStore().reload()
  }

  // 原 loadFolder（js:6712）：进入目录。opts：{skipPush, scrollTop, restoreScrollTop}。
  // applyFilter=true 时把当前目录写入主列表筛选并重载（原 currentFolderFilter=folderCurrentPath; reloadSongs()）。
  function loadPath(p, applyFilter, opts = {}) {
    const clean = filepathClean(p)
    if (!opts.skipPush && clean && currentPath.value && clean !== filepathClean(currentPath.value)) {
      navStack.value.push({ path: currentPath.value, scrollTop: opts.scrollTop || 0 })
    }
    const seq = ++reqSeq.value
    loadPathCursor = clean
    entries.value = []
    hasMore.value = false
    loadingMore.value = false
    listError.value = ''
    loading.value = true
    api(folderUrl(clean, 0))
      .then(json)
      .then((j) => {
        if (seq !== reqSeq.value || !open.value) return // 原 guard：seq!==folderReqSeq||!folderSidebarOpen
        currentPath.value = j.path || ''
        loadPathCursor = currentPath.value
        total.value = j.total || 0
        totalDirs.value = j.total_dirs || 0
        totalFiles.value = j.total_files || 0
        hasMore.value = !!j.has_more
        entries.value = j.entries || []
        breadcrumbs.value = j.breadcrumbs || []
        if (opts.restoreScrollTop !== undefined) restoreScrollTop.value = opts.restoreScrollTop || 0
        if (applyFilter) {
          filter.value = currentPath.value
          useSongsStore().reload()
        }
      })
      .catch((e) => {
        if (seq !== reqSeq.value) return
        const msg = String((e && e.message) || e)
        listError.value = '加载失败: ' + msg // 原 .warn div 文案照抄
        setStatus('文件夹加载失败: ' + msg)
      })
      .finally(() => {
        if (seq === reqSeq.value) loading.value = false
      })
  }

  // 原 goBackFolder（js:6703）：弹栈回到上一位置（应用筛选 + 还原滚动位置）
  function goBack() {
    if (!navStack.value.length) return
    const prev = navStack.value.pop()
    loadPath(prev.path, true, { restoreScrollTop: prev.scrollTop || 0, skipPush: true })
  }

  // 原 folderLoadMorePage（js:6817）：增量加载 200/页，以 folderLoadPath 为准
  function loadMorePage() {
    if (loadingMore.value || !hasMore.value || !open.value) return
    loadingMore.value = true
    const seq = reqSeq.value
    const from = entries.value.length
    api(folderUrl(loadPathCursor, from))
      .then(json)
      .then((j) => {
        loadingMore.value = false
        if (seq !== reqSeq.value || !open.value) return
        const fresh = j.entries || []
        if (!fresh.length) {
          hasMore.value = false
          return
        }
        total.value = j.total || total.value
        totalDirs.value = j.total_dirs || totalDirs.value
        totalFiles.value = j.total_files || totalFiles.value
        hasMore.value = !!j.has_more
        entries.value = entries.value.concat(fresh)
      })
      .catch((e) => {
        loadingMore.value = false
        setStatus('加载更多失败: ' + String((e && e.message) || e))
      })
  }

  // 原滚动监听（js:7856-7862）：scroll 事件（passive）+ rAF + scrollPending 节流；
  // 距底部 600px 内触发增量加载（原 folderMaybeLoadMore js:6812 阈值）。
  // 组件 onMounted 调用并拿到解绑函数，onBeforeUnmount 调用。
  function bindScroll(listEl) {
    if (!listEl) return () => {}
    const handler = () => {
      if (scrollPending.value) return
      scrollPending.value = true
      requestAnimationFrame(() => {
        scrollPending.value = false
        if (!open.value || !hasMore.value || loadingMore.value) return
        if (listEl.scrollTop + listEl.clientHeight >= listEl.scrollHeight - 600) loadMorePage()
      })
    }
    listEl.addEventListener('scroll', handler, { passive: true })
    scrollUnbind = () => listEl.removeEventListener('scroll', handler)
    return scrollUnbind
  }

  // goBack 滚动还原：组件 watch entries 变化时消费（原 loadFolder opts.restoreScrollTop 语义）
  function consumeRestoreScroll() {
    const v = restoreScrollTop.value
    restoreScrollTop.value = null
    return v
  }

  return {
    open, currentPath, filter, navStack, reqSeq,
    entries, total, totalDirs, totalFiles,
    hasMore, loadingMore, scrollPending, loading,
    listError, breadcrumbs, restoreScrollTop,
    filepathClean, folderUrl, toggleSidebar, closeSidebar,
    loadPath, goBack, loadMorePage, bindScroll, consumeRestoreScroll,
  }
})