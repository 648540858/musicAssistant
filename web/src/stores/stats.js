// 曲库统计 store（原 web.go lastStatsData/statMetaDefs/openStats/showStatsSongs/statLoadSongs js:5990-6226 移植）。
// 数据获取与分页状态在此；DOM 渲染/图表动画在 StatsModal.vue。

import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, json } from '../api/client.js'
import { fmtAudioTime } from '../utils/format.js'

// 指标定义照抄 statMetaDefs（internal/app/web.go:5991-5998）
export const statMetaDefs = [
  ['title', '歌名元数据完整度', 'missingTitle'],
  ['artist', '歌手元数据完整度', 'missingArtist'],
  ['album', '专辑元数据完整度', 'missingAlbum'],
  ['year', '年份元数据完整度', 'missingYear'],
  ['track', '曲目号元数据完整度', 'missingTrack'],
  ['disc', '碟号元数据完整度', 'missingDisc'],
]

// statPct（照抄）：n/total 百分比，钳 0..100，保留 1 位小数
export function statPct(n, total) {
  if (!total) return 0
  return Math.max(0, Math.min(100, Math.round((n / total) * 1000) / 10))
}

// statBarColor（照抄）
export function statBarColor(pct) {
  return pct >= 80 ? '#3aa675' : (pct >= 40 ? '#d99a2b' : '#d9534f')
}

// cntForStat（照抄）：按 key 取缺失计数
export function cntForStat(j, key) {
  if (!j) return 0
  if (key === 'missingArtist') return j.missingArtist || 0
  if (key === 'missingAlbum') return j.missingAlbum || 0
  if (key === 'missingYear') return j.missingYear || 0
  if (key === 'missingTrack') return j.missingTrack || 0
  if (key === 'missingDisc') return j.missingDisc || 0
  if (key === 'missingTitle') return j.missingTitle || 0
  return 0
}

// statFilterLabel（照抄 js:6155-6182）：筛选 key → 列表标题文案
export function statFilterLabel(filter) {
  if (filter === 'all') return '全部歌曲'
  if (filter === 'large') return '超过 50MB 的大文件'
  if (filter === 'short') return '时长小于 1 分钟的歌曲'
  if (filter === 'missing:any') return '存在标签缺失的歌曲'
  if (filter === 'missing:lyrics') return '缺少歌词的歌曲'
  if (filter === 'missing:cover') return '缺少封面的歌曲'
  if (filter === 'missing:artist') return '缺少/未知歌手的歌曲'
  if (filter === 'missing:album') return '缺少专辑的歌曲'
  if (filter === 'missing:year') return '缺少年份的歌曲'
  if (filter === 'missing:track') return '缺少曲目号的歌曲'
  if (filter === 'missing:disc') return '缺少碟号的歌曲'
  if (filter === 'missing:title') return '缺少歌名的歌曲'
  if (filter === 'have:lyrics' || filter === 'with:lyrics') return '已有歌词的歌曲'
  if (filter === 'have:cover' || filter === 'with:cover') return '已有封面的歌曲'
  if (filter === 'have:artist') return '已有歌手信息的歌曲'
  if (filter === 'have:album') return '已有专辑信息的歌曲'
  if (filter === 'have:year') return '已有年份信息的歌曲'
  if (filter === 'have:track') return '已有曲目号信息的歌曲'
  if (filter === 'have:disc') return '已有碟号信息的歌曲'
  if (filter === 'have:title') return '已有歌名的歌曲'
  if (filter.indexOf('format:') === 0) return '格式为 ' + filter.slice(7).toUpperCase() + ' 的歌曲'
  if (filter === 'missing:any') return '存在标签缺失的歌曲'
  return filter
}

export const useStatsStore = defineStore('stats', () => {
  const lastStatsData = ref(null) // 原 lastStatsData：概览数据（供"返回统计"重渲染）
  const statsError = ref('') // 原 openStats catch 的 warn 文案
  const statsLoading = ref(false)
  const statOpen = ref(false)
  const view = ref('overview') // 'overview' | 'list'（原同一 #modal 内切换两种渲染）

  // 原 statList* 状态（web.go:6148-6151）
  const statListFilter = ref('')
  const statListPage = ref(1)
  const statListPageSize = 100
  const statListTotal = ref(0)
  const statListSongs = ref([])
  const statListLoading = ref(false)
  const statListInfo = ref('') // statListInfo："共 N 首"
  const statPageInfo = ref('') // statPageInfo："第 x / y 页 · 本页 n 首"
  const statListError = ref('') // statLoadSongs catch 的 warn 文案

  const filterLabel = computed(() => statFilterLabel(statListFilter.value))
  const modalTitle = computed(() =>
    view.value === 'list' ? '曲库统计 - ' + statFilterLabel(statListFilter.value) : '曲库统计'
  )
  const totalPages = computed(() => Math.ceil(statListTotal.value / statListPageSize) || 1)

  // statListArgs（照抄 web.go:6153-6169）：filter → /api/statsSongs 查询串
  function statListArgs() {
    const filter = statListFilter.value
    const args = []
    if (filter === 'all') args.push('missing=all')
    else if (filter === 'large') args.push('large=1')
    else if (filter === 'short') args.push('short=1')
    else if (filter === 'missing:any') args.push('missing=any')
    else if (filter.indexOf('missing:') === 0) args.push('missing=' + encodeURIComponent(filter.slice(8)))
    else if (filter.indexOf('have:') === 0 || filter.indexOf('with:') === 0) args.push('have=' + encodeURIComponent(filter.slice(filter.indexOf(':') + 1)))
    else if (filter.indexOf('format:') === 0) { args.push('missing=format'); args.push('value=' + encodeURIComponent(filter.slice(7))) }
    args.push('limit=' + statListPageSize)
    args.push('offset=' + ((statListPage.value - 1) * statListPageSize))
    return args.join('&')
  }

  // openStats（照抄 web.go:6014）：GET /api/stats → lastStatsData；失败 → statsError
  async function openStats() {
    if (statsLoading.value) return
    statOpen.value = true
    statsLoading.value = true
    view.value = 'overview'
    statsError.value = ''
    statListError.value = ''
    try {
      const j = await json(await api('/api/stats'))
      if (j.error) throw new Error(j.error)
      lastStatsData.value = j
    } catch (e) {
      statsError.value = '统计失败: ' + String((e && e.message) || e)
    } finally {
      statsLoading.value = false
    }
  }

  // showStatsSongs（照抄 web.go:6170）：切换筛选、回到第 1 页并加载明细
  function showStatsSongs(filter) {
    statListFilter.value = filter
    statListPage.value = 1
    view.value = 'list'
    statLoadSongs()
  }

  // 返回统计（照抄 statBackBtn：有 lastStatsData 重渲染概览，否则重新 openStats）
  function backToOverview() {
    if (lastStatsData.value) {
      view.value = 'overview'
    } else {
      openStats()
    }
  }

  function refreshList() {
    statLoadSongs()
  }

  function prevPage() {
    if (statListPage.value > 1) {
      statListPage.value--
      statLoadSongs()
    }
  }

  function nextPage() {
    statListPage.value++
    statLoadSongs()
  }

  // statLoadSongs（照抄 web.go:6185）：GET /api/statsSongs?<statListArgs>
  async function statLoadSongs() {
    if (statListLoading.value) return
    statListLoading.value = true
    statListInfo.value = '加载中...'
    statListError.value = ''
    try {
      const j = await json(await api('/api/statsSongs?' + statListArgs()))
      if (j.error) throw new Error(j.error)
      const songs = j.songs || []
      statListTotal.value = Number(j.total || 0)
      statListInfo.value = '共 ' + statListTotal.value + ' 首'
      statPageInfo.value = '第 ' + statListPage.value + ' / ' + totalPages.value + ' 页 · 本页 ' + songs.length + ' 首'
      statListSongs.value = songs
    } catch (e) {
      statListError.value = '加载失败: ' + String((e && e.message) || e)
      statListInfo.value = ''
      statListSongs.value = []
    } finally {
      statListLoading.value = false
    }
  }

  // 明细行 meta 文案（照抄 statLoadSongs 内 meta 构造）
  function songMeta(s) {
    const meta = []
    if (s.artist || s.unknownArtist) meta.push(s.artist || '未知歌手')
    if (s.album) meta.push(s.album)
    if (s.year) meta.push(s.year)
    if (s.format) meta.push(String(s.format).toUpperCase())
    if (s.duration) meta.push(fmtAudioTime(Number(s.duration) || 0))
    if (!String(s.title || '').trim()) meta.push('缺歌名')
    if (!String(s.album || '').trim()) meta.push('缺专辑')
    if (!String(s.year || '').trim()) meta.push('缺年份')
    if (!String(s.track || '').trim()) meta.push('缺曲目号')
    if (!String(s.disc || '').trim()) meta.push('缺碟号')
    if (!s.hasLyrics) meta.push('缺歌词')
    if (!s.hasCover) meta.push('缺封面')
    return meta.join(' · ')
  }

  function close() {
    statOpen.value = false
  }

  return {
    lastStatsData, statsError, statsLoading, statOpen, view,
    statListFilter, statListPage, statListPageSize, statListTotal,
    statListSongs, statListLoading, statListInfo, statPageInfo, statListError,
    filterLabel, modalTitle, totalPages,
    statListArgs, openStats, showStatsSongs, backToOverview, refreshList,
    prevPage, nextPage, statLoadSongs, songMeta, close,
  }
})
