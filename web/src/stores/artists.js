// 歌手侧栏 store（原 internal/app/web.go js:3557-3760 歌手侧栏域移植）。
// 状态对照：open=artistSideOpen、data=artistSideData、loaded=artistSideLoaded、
// selectedKey=selectedArtistKey（''=显示全部歌曲）、renderToken=artistRenderToken（渲染令牌防陈旧批次）；
// artistStatsPromise 为非响应式单例 Promise（统计请求去重，失败后清空允许重试）。
import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json } from '../api/client.js'
import { useSongsStore } from './songs.js'
import { useFolderStore } from './folders.js'

export const useArtistStore = defineStore('artists', () => {
  const open = ref(false) // artistSideOpen（js:3558）
  const data = ref([]) // artistSideData（js:3559）
  const loaded = ref(false) // artistSideLoaded（js:3560）
  const selectedKey = ref('') // selectedArtistKey（js:3561）
  const renderToken = ref(0) // artistRenderToken（js:3659）：每次渲染递增，旧批次 pump 检测到令牌变化即丢弃
  const loadError = ref('') // 加载/刷新失败文案（原渲染进 #artistSideList 的 .artist-empty）

  let statsPromise = null // artistStatsPromise（js:3618）：非响应式，仅做请求单例

  // 原 isMobileLayout()（js:3562）：innerWidth<=900 为移动端布局
  function isMobileLayout() {
    return window.innerWidth <= 900
  }

  // 原 fetchArtistStats（js:3619）：去重——同一时刻只发一次 /api/artists 请求
  // （init 预取与点击共用同一个 Promise）；失败后清空缓存允许重试。
  function fetchStats() {
    if (statsPromise) return statsPromise
    statsPromise = api('/api/artists')
      .then((r) => json(r))
      .then((list) => {
        data.value = Array.isArray(list) ? list : []
        loaded.value = true
        return true
      })
      .catch((e) => {
        statsPromise = null // 失败后允许重试（原 artistStatsPromise=null; throw e）
        throw e
      })
    return statsPromise
  }

  // 原 loadArtistStats（js:3645）：异步拉取；loading 展示由组件负责（v-if !loaded），
  // 失败文案照抄「加载歌手列表失败: …」。
  function loadStats() {
    loadError.value = ''
    return fetchStats().catch((e) => {
      loadError.value = '加载歌手列表失败: ' + String((e && e.message) || e)
      return false
    })
  }

  // 原 refreshArtistStats（js:3632）：强制重新拉取（清掉缓存 Promise）并重渲染；
  // 失败文案照抄「更新歌手列表失败: …」。
  function refreshStats() {
    statsPromise = null
    loadError.value = ''
    return fetchStats().catch((e) => {
      loadError.value = '更新歌手列表失败: ' + String((e && e.message) || e)
      return false
    })
  }

  // 渲染令牌：组件分批渲染 pump 用它丢弃陈旧批次（原 renderArtistSideList 的 ++artistRenderToken）
  function bumpRenderToken() {
    renderToken.value++
    return renderToken.value
  }

  // 原 toggleArtistSidebar（js:3582）：已打开则关闭；歌手列表与文件浏览互斥
  // （打开其中一个时自动关闭另一个）。未加载过则触发拉取（原 else loadArtistStats()）。
  function toggleSidebar() {
    if (open.value) {
      closeSidebar()
      return
    }
    const folders = useFolderStore() // 运行时解析，避免模块初始化期的相互依赖
    if (folders.open) folders.closeSidebar()
    open.value = true
    if (!loaded.value) loadStats()
  }

  // 原 closeArtistSidebar（js:3593）：关闭后不回头初始状态——保留当前歌手筛选
  function closeSidebar() {
    open.value = false
  }

  // 原 selectArtistKey（js:3739）：设置选中歌手 → songsStore.artistKey + reload；
  // 仅在变化时重载；移动端全屏展示，选择后回到歌曲列表（关闭侧栏），PC 端保持打开。
  function selectArtist(key) {
    key = String(key || '')
    const changed = selectedKey.value !== key
    selectedKey.value = key
    const songs = useSongsStore()
    songs.artistKey = key
    if (key && changed) songs.filter = '' // 选择歌手时清空列表筛选条件，避免叠加导致歌手歌曲被过滤为空
    if (changed) songs.reload() // 原 reloadSongs()（artist 参数取自 selectedArtistKey）
    if (isMobileLayout()) closeSidebar()
  }

  // 原 clearArtistFilter（js:3598）：清除歌手筛选并无条件重载
  function clearFilter() {
    selectedKey.value = ''
    const songs = useSongsStore()
    songs.artistKey = ''
    songs.reload()
  }

  // 原 initArtistSidebar（js:3572）：PC 端默认打开歌手列表；手机端默认不打开，
  // 手动打开时全屏展示——后台预取统计，点击歌手按钮时立即展示，无需等待网络。
  // 由 App.vue onMounted 调用（原 load() js:3552 内初始化）。
  function init() {
    open.value = !isMobileLayout()
    if (open.value) loadStats()
    else fetchStats().catch(() => {}) // 手机端后台预取：静默失败，点击时再走 loadStats
  }

  // 原 updateArtistChip（js:3607）的响应式等价：chip 仅在侧栏关闭且有筛选时显示；
  // 显示名从 artistSideData 按 key 查（it.key||it.name 匹配），查不到回退 key。
  const chipVisible = computed(() => !open.value && selectedKey.value !== '')
  const chipName = computed(() => {
    const key = selectedKey.value
    if (!key) return ''
    for (const it of data.value) {
      if (String(it.key || it.name || '') === key) return String(it.name || key)
    }
    return key
  })

  return {
    open, data, loaded, selectedKey, renderToken, loadError,
    isMobileLayout, fetchStats, loadStats, refreshStats, bumpRenderToken,
    toggleSidebar, closeSidebar, selectArtist, clearFilter, init,
    chipVisible, chipName,
  }
})