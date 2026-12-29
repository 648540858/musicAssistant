<script setup>
// 歌手侧栏（原 internal/app/web.go body() 1915-1921 DOM + js:3557-3760 逻辑移植）。
// 分批渲染照抄 renderArtistSideList：首屏 CHUNK=150，setTimeout(pump,40) 逐批追加，
// artistRenderToken 防陈旧批次（store.renderToken）。统计请求单例/刷新语义在 stores/artists.js。
import { ref, computed, watch, onBeforeUnmount } from 'vue'
import Loading from './Loading.vue'
import { base } from '../api/client.js'
import { useArtistStore } from '../stores/artists.js'

const CHUNK = 150 // 原 renderArtistSideList 分批块大小（js:3667）
const artistStore = useArtistStore()

const query = ref('')
const refreshing = ref(false)
const renderedCount = ref(0)
const failedCovers = ref(new Set())
let pumpTimer = null

const items = computed(() => {
  const q = query.value.trim().toLowerCase()
  const all = artistStore.data || []
  if (!q) return all
  return all.filter((it) => String(it.name || '').toLowerCase().indexOf(q) >= 0) // 原 name.toLowerCase().indexOf(q)>=0
})

const totalSongs = computed(() => {
  let n = 0
  for (const it of artistStore.data || []) n += Number(it.songs || 0)
  return n
})

// 原 renderArtistSideList 的 count em 文案：artistSideData.length ? ' · '+len : ''
const countText = computed(() => (artistStore.data.length ? ' · ' + artistStore.data.length : ''))

const loadingText = computed(() => (refreshing.value ? '正在更新歌手列表...' : '正在加载歌手列表...'))
const showLoading = computed(() => (refreshing.value || !artistStore.loaded) && !artistStore.loadError)

function itemKey(it) {
  return String(it.key || it.name || '')
}
function isSelected(it) {
  return itemKey(it) === artistStore.selectedKey
}
function coverUrl(it) {
  const coverPath = String(it.coverPath || '')
  return base + '/api/cover?path=' + encodeURIComponent(coverPath) + '&t=' + encodeURIComponent(String(it.coverT || '0'))
}
function coverFailed(it) {
  const p = String(it.coverPath || '')
  return !p || failedCovers.value.has(p)
}
// 原 wireArtistCoverImgs onerror（js:3651）：封面加载失败回退 music 图标
function onCoverError(it) {
  const p = String(it.coverPath || '')
  if (!p) return
  failedCovers.value = new Set([...failedCovers.value, p])
}

function onSelect(key) {
  artistStore.selectArtist(key)
}
async function onRefresh() {
  if (refreshing.value) return
  refreshing.value = true
  try {
    await artistStore.refreshStats()
  } finally {
    refreshing.value = false
  }
}

// 分批渲染 pump（原 renderArtistSideList 的 setTimeout 链）：令牌不符即丢弃陈旧批次
function startRender() {
  const token = artistStore.bumpRenderToken()
  renderedCount.value = Math.min(items.value.length, CHUNK)
  pump(token)
}
function pump(token) {
  if (token !== artistStore.renderToken) return // 已有更新的渲染，旧批次作废
  if (renderedCount.value >= items.value.length) return
  pumpTimer = setTimeout(() => {
    renderedCount.value = Math.min(renderedCount.value + CHUNK, items.value.length)
    pump(token)
  }, 40)
}

// 数据到达/搜索词变化 → 重渲染（原 oninput / 数据加载回调都走 renderArtistSideList）
watch(items, () => startRender(), { immediate: true })
onBeforeUnmount(() => {
  if (pumpTimer) clearTimeout(pumpTimer)
})
</script>

<template>
  <aside id="artistSidebar" class="artist-sidebar" :class="{ hidden: !artistStore.open }">
    <div class="artist-side-head">
      <span>
        <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4"/><path d="M4 20c0-3.3 3.6-6 8-6s8 2.7 8 6"/></svg>
        歌手<em id="artistSideCount" class="artist-side-count">{{ countText }}</em>
      </span>
      <div class="artist-side-head-btns">
        <button id="artistSideRefreshBtn" type="button" title="刷新歌手列表" aria-label="刷新歌手列表" :disabled="refreshing" :aria-busy="refreshing" @click="onRefresh"><span v-if="refreshing" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i></button>
        <button id="artistSideCloseBtn" type="button" title="关闭" aria-label="关闭歌手列表" @click="artistStore.closeSidebar()"><i class="iconfont ri-close-line"></i></button>
      </div>
    </div>
    <div class="artist-side-search">
      <span class="search-icon"><svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg></span>
      <input id="artistSideQ" type="text" placeholder="搜索歌手" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" v-model="query" @keydown.esc="query = ''" />
      <button v-if="query" class="search-clear-btn artist-search-clear" type="button" title="清空搜索" aria-label="清空搜索" @click="query = ''"><i class="iconfont ri-close-line"></i></button>
    </div>
    <div id="artistSideList" class="artist-side-list">
      <Loading v-if="showLoading" :text="loadingText" />
      <div v-else-if="artistStore.loadError" class="artist-empty">{{ artistStore.loadError }}</div>
      <div v-else-if="query.trim() && items.length === 0" class="artist-empty">没有匹配的歌手</div>
      <div v-else-if="!query.trim() && artistStore.data.length === 0 && artistStore.loaded" class="artist-empty">暂无歌手数据</div>
      <template v-else>
        <div v-if="!query.trim()" class="artist-item" :class="{ selected: artistStore.selectedKey === '' }" data-key="" title="显示全部歌曲" @click="onSelect('')">
          <span class="artist-avatar"><i class="iconfont ri-music-2-fill"></i></span>
          <span class="artist-item-main">
            <span class="artist-item-name">全部歌曲</span>
            <span class="artist-item-meta">{{ totalSongs }} 首歌曲</span>
          </span>
        </div>
        <div
          v-for="it in items.slice(0, renderedCount)"
          :key="itemKey(it)"
          class="artist-item"
          :class="{ selected: isSelected(it) }"
          :data-key="itemKey(it)"
          :title="String(it.name || '')"
          @click="onSelect(itemKey(it))"
        >
          <span class="artist-avatar">
            <img v-if="!coverFailed(it)" loading="lazy" decoding="async" :src="coverUrl(it)" alt="" @error="onCoverError(it)" />
            <i v-else class="iconfont ri-music-2-fill"></i>
          </span>
          <span class="artist-item-main">
            <span class="artist-item-name">{{ it.name || '' }}</span>
            <span class="artist-item-meta">{{ it.songs || 0 }} 首歌 · {{ it.albums || 0 }} 张专辑</span>
          </span>
        </div>
      </template>
    </div>
  </aside>
</template>