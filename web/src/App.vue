<script setup>
// 应用根组件（.app-layout > .main-content 骨架照抄 internal/app/web.go body()）。
// 曲库列表域：AppHeader（搜索/排序/筛选/歌手 chip）+ AppToolbar（扫描等）+ SongCardList（无限滚动卡片列表）。
// 卡片 play/edit/scrape 与工具栏各操作暂用占位提示（播放器/编辑/刮削/各弹窗属后续移植域）。
import { onMounted } from 'vue'
import { installModalDrag } from './composables/useModalDrag.js'
import { initTheme } from './composables/useTheme.js'
import { statusText, showToast } from './composables/useToast.js'
import { useSongsStore } from './stores/songs.js'
import ToastHost from './components/ToastHost.vue'
import AppDialog from './components/AppDialog.vue'
import GatewayAuthModal from './components/GatewayAuthModal.vue'
import AppHeader from './components/AppHeader.vue'
import AppToolbar from './components/AppToolbar.vue'
import SongCardList from './components/SongCardList.vue'

const songsStore = useSongsStore()

function placeholder() { showToast('功能移植中…') }

onMounted(() => {
  initTheme()
  installModalDrag()
  songsStore.load() // 原 load()（js:3552）的首次加载部分
})
</script>

<template>
  <div class="app-layout">
    <div class="main-content">
      <AppHeader @toggle-artist-sidebar="placeholder" @toggle-folder-sidebar="placeholder" />
      <AppToolbar @batch="placeholder" @organize="placeholder" @tools="placeholder" @fn="placeholder" @stats="placeholder" @trash="placeholder" @settings="placeholder" />
      <div id="status" class="status">{{ statusText }}</div>
      <SongCardList @play="placeholder" @edit="placeholder" @scrape="placeholder" />
    </div>
  </div>
  <ToastHost />
  <AppDialog />
  <GatewayAuthModal />
</template>
