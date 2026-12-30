<script setup>
// 页头（.hdr 骨架照抄 internal/app/web.go body() 1918-1936 区段）。
// 搜索框：Enter（显式操作）总是 reload；失焦 change 仅当 query 与上次已应用值不同才 reload。
// 修复：回车搜索后点击卡片时失焦触发 change → 重复 reload 吞掉点击（只刷新不播放）的缺陷。
// 排序/筛选：CustomSelect（原 initSortSelect/initCustomSelect('filterControl')，选项点击 → reloadSongs）。
// 歌手按钮/文件夹按钮只 emit 事件（左侧侧栏属后续移植域）；歌手 chip 显示当前筛选 + 清除。
import { ref, computed, onMounted, onBeforeUnmount } from 'vue'
import CustomSelect from './CustomSelect.vue'
import { useSongsStore } from '../stores/songs.js'

const emit = defineEmits(['toggle-artist-sidebar', 'toggle-folder-sidebar'])
const store = useSongsStore()

// 排序：field[歌名 title/时间 time] × dir[升序 asc/降序 desc]（原 #sortControl 菜单）
const sortGroups = [
  { key: 'field', options: [
    { value: 'title', label: '歌名' },
    { value: 'time', label: '时间' },
  ] },
  { key: 'dir', options: [
    { value: 'asc', label: '升序' },
    { value: 'desc', label: '降序' },
  ] },
]
const sortModel = computed({
  get: () => store.sort,
  set: (v) => {
    store.sort = { field: String(v && v.field || 'title'), dir: String(v && v.dir || 'asc') }
    store.reload()
  },
})

// 筛选：单组 10 个选项（原 #filterControl 菜单，照抄文案）
const filterGroups = [{ key: '', options: [
  { value: '', label: '全部' },
  { value: 'incomplete', label: '元数据缺失' },
  { value: 'title', label: '缺歌名' },
  { value: 'artist', label: '缺歌手' },
  { value: 'lyrics', label: '缺歌词' },
  { value: 'cover', label: '缺封面' },
  { value: 'album', label: '缺专辑' },
  { value: 'year', label: '缺年份' },
  { value: 'track', label: '缺曲目号' },
  { value: 'disc', label: '缺碟号' },
] }]
const filterModel = computed({
  get: () => store.filter,
  set: (v) => {
    store.filter = String(v || '')
    store.reload()
  },
})

// 搜索框 v-model 绑定 store.query。
// appliedQuery 记录上次已应用搜索的 query（trim 匹配，与 buildArgs 一致）：
// Enter 总是重载；失焦 change 仅在 query 变化时重载（回车后失焦不再重复重载）。
let appliedQuery = null
const q = computed({
  get: () => store.query,
  set: (v) => { store.query = String(v || '') },
})
function onSearchEnter() {
  appliedQuery = String(store.query || '').trim()
  store.reload()
}
function onSearchBlurChange() {
  const v = String(store.query || '').trim()
  if (appliedQuery !== null && v === appliedQuery) return // 上次已应用搜索后失焦（query 未变），跳过重复重载
  appliedQuery = v
  store.reload()
}
function clearSearch() {
  if (!store.query) return
  store.query = ''
  appliedQuery = ''
  store.reload()
}
function refreshList() {
  if (store.listLoading) return
  store.reload()
}

// 回到顶部按钮：scrollY>300 显示（原 updateScrollTopBtn，js:7890-7892 区段）
const showScrollTop = ref(false)
let scrollTick = false
let scrollHandler = null
function onScroll() {
  if (scrollTick) return
  scrollTick = true
  window.requestAnimationFrame(() => {
    scrollTick = false
    showScrollTop.value = window.scrollY > 300
  })
}
function scrollTop() {
  try { window.scrollTo({ top: 0, behavior: 'smooth' }) } catch (e) { window.scrollTo(0, 0) }
}

// 歌手 chip：显示当前歌手筛选；清除 → 重载。
// 原版名字从 artistSideData 按 key 查显示名（且需 !artistSideOpen）；侧栏未移植，直接显示 key（见交付说明③）。
const chipVisible = computed(() => store.artistKey !== '')
function clearArtistFilter() {
  store.artistKey = ''
  store.reload()
}

onMounted(() => {
  scrollHandler = onScroll
  window.addEventListener('scroll', scrollHandler, { passive: true })
})
onBeforeUnmount(() => {
  if (scrollHandler) window.removeEventListener('scroll', scrollHandler)
})
</script>

<template>
  <div class="hdr">
    <button id="artistBtn" class="hdr-folder-btn hdr-artist-btn" type="button" title="打开/关闭左侧歌手列表" aria-label="歌手列表" aria-pressed="false" @click="emit('toggle-artist-sidebar')">
      <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4" /><path d="M4 20c0-3.3 3.6-6 8-6s8 2.7 8 6" /></svg>
    </button>
    <button id="folderBtn" class="hdr-folder-btn" type="button" title="打开/关闭左侧文件浏览" aria-label="文件浏览" aria-pressed="false" @click="emit('toggle-folder-sidebar')">
      <i class="iconfont ri-folder-settings-line"></i>
    </button>
    <div class="search-wrap">
      <span class="search-icon">
        <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="7" /><path d="m20 20-3.5-3.5" /></svg>
      </span>
      <input id="q" v-model="q" class="input" placeholder="搜索歌 / 歌手 / 专辑 / 路径" @change="onSearchBlurChange" @keydown.enter.prevent="onSearchEnter" @keydown.esc.prevent="clearSearch" />
      <button v-if="q" class="search-clear-btn" type="button" title="清空搜索" aria-label="清空搜索" @click="clearSearch"><i class="iconfont ri-close-line"></i></button>
      <button id="scrollTopBtn" class="scroll-top-btn" :class="{ hidden: !showScrollTop }" type="button" title="回到顶部" aria-label="回到顶部" @click="scrollTop">
        <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5" /><path d="m5 12 7-7 7 7" /></svg>
      </button>
    </div>
    <div class="hdr-filters">
      <span class="sort-control">
        <CustomSelect :groups="sortGroups" v-model="sortModel" title="排序方式">
          <template #icon>
            <svg class="sort-icon" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21 16-4 4-4-4" /><path d="M17 20V4" /><path d="m3 8 4-4 4 4" /><path d="M7 4v16" /></svg>
          </template>
        </CustomSelect>
      </span>
      <span class="filter-control">
        <CustomSelect :groups="filterGroups" v-model="filterModel" title="筛选歌曲">
          <template #icon>
            <svg class="filter-icon" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 4h18l-7 8.2V19l-4 2v-8.8L3 4z" /></svg>
          </template>
        </CustomSelect>
      </span>
      <button id="listRefreshBtn" class="hdr-folder-btn hdr-refresh-btn" type="button" title="刷新歌曲列表" aria-label="刷新歌曲列表" :disabled="store.listLoading" @click="refreshList">
        <span v-if="store.listLoading" class="ma-spinner"></span>
        <i v-else class="iconfont ri-refresh-line"></i>
      </button>
    </div>
    <span id="artistChip" class="artist-chip" :class="{ hidden: !chipVisible }" title="当前歌手筛选">
      <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4" /><path d="M4 20c0-3.3 3.6 6 8-6s8 2.7 8 6" /></svg>
      <span id="artistChipName" class="artist-chip-name">{{ store.artistKey }}</span>
      <button id="artistChipClose" type="button" title="清除歌手筛选" aria-label="清除歌手筛选" @click="clearArtistFilter"><i class="iconfont ri-close-line"></i></button>
    </span>
  </div>
</template>
