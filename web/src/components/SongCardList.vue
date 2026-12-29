<script setup>
// 歌曲卡片列表（原 #cards 容器 + loadSongsPage/maybeAutoLoadMore/onListScroll js:3953-4030, 7886-7904 移植）。
// 无限滚动：window scroll 监听（passive + rAF 节流，照抄 listScrollTick 语义），
// 接近底部（400px 阈值）自动调 store.loadMore()。
import { computed, nextTick, onMounted, onBeforeUnmount, watch } from 'vue'
import { useSongsStore } from '../stores/songs.js'
import SongCard from './SongCard.vue'
import Loading from './Loading.vue'

const emit = defineEmits(['play', 'edit'])
const store = useSongsStore()

let scrollTick = false
let scrollHandler = null
let resizeHandler = null

// 原 maybeAutoLoadMore（js:3953-3960）：距底部 <400px 且还有未加载数据时自动加载下一页
function maybeAutoLoadMore() {
  if (store.listLoading || store.totalCount <= 0 || store.loadedCount >= store.totalCount) return
  const doc = document.documentElement
  const scrollBottom = window.innerHeight + (window.scrollY || doc.scrollTop || 0)
  const docHeight = Math.max(document.body.scrollHeight, doc.scrollHeight)
  if (scrollBottom >= docHeight - 400) store.loadMore()
}

// 原 onListScroll（js:7887 附近）：rAF 节流。
// 原实现还调 updateScrollTopBtn()/closeAllCustomSelects()：前者由 AppHeader 自有监听处理，后者省略（见交付说明⑥）。
function onListScroll() {
  if (scrollTick) return
  scrollTick = true
  window.requestAnimationFrame(() => {
    scrollTick = false
    maybeAutoLoadMore()
  })
}

// 原 loadSongsPage 尾部 setTimeout(maybeAutoLoadMore, 50)：每页加载结束后再检查一次是否接近底部
watch(() => store.listLoading, (loading) => {
  if (!loading) setTimeout(maybeAutoLoadMore, 50)
})

// 选中歌曲需要滚动可见时（原 selectCard(p, true)），平滑滚动到卡片中部
watch(() => store.selectedPath, async (p) => {
  if (!p || !store.scrollSelected) return
  store.scrollSelected = false
  await nextTick()
  const el = document.querySelector('#cards .card[data-path="' + String(p).replace(/\\/g, '\\\\').replace(/"/g, '\\"') + '"]')
  if (el && el.scrollIntoView) el.scrollIntoView({ behavior: 'smooth', block: 'center' })
})

onMounted(() => {
  scrollHandler = onListScroll
  window.addEventListener('scroll', scrollHandler, { passive: true })
  resizeHandler = maybeAutoLoadMore
  window.addEventListener('resize', resizeHandler)
  // 首屏加载完成后（若列表不足一屏）补一次底部检查
  setTimeout(maybeAutoLoadMore, 50)
})

onBeforeUnmount(() => {
  if (scrollHandler) window.removeEventListener('scroll', scrollHandler)
  if (resizeHandler) window.removeEventListener('resize', resizeHandler)
})

// 原 updatePagerStatus（js:3946-3952）文案照抄
const pagerInfo = computed(() => {
  if (store.loadedCount >= store.totalCount) return '已显示全部 ' + store.loadedCount + ' 首'
  return '已显示 ' + store.loadedCount + ' / 共 ' + store.totalCount + ' 首（向下滚动自动加载）'
})
</script>

<template>
  <div id="cards" class="cards">
    <Loading v-if="store.listLoading && store.songs.length === 0" text="加载歌曲列表..." />
    <SongCard v-for="s in store.songs" :key="s.path" :song="s" :selected="store.selectedPath === s.path"
      @select="store.selectSong($event)" @play="emit('play', $event)" @edit="emit('edit', $event)" />
    <div v-if="store.listLoading && store.songs.length > 0" class="cards-more-loading">
      <Loading text="加载更多歌曲..." />
    </div>
    <div v-if="!store.listLoading && store.loadError && store.songs.length === 0" class="warn" style="grid-column:1/-1;padding:20px">加载歌曲列表失败: {{ store.loadError }}</div>
    <div v-else-if="!store.listLoading && !store.loadError && store.songs.length === 0" class="ma-loading"><span>暂无歌曲</span></div>
  </div>
  <div id="pager" class="pager" :class="{ hidden: store.totalCount <= 0 }">
    <span id="pagerInfo" class="muted">{{ pagerInfo }}</span>
  </div>
</template>
