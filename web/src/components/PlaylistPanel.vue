<script setup>
// 右侧播放列表面板（原 internal/app/web.go playlistPanel markup 1976-1984 + renderPlaylist js:5215-5240 移植）。
// 队列行点击 → switchPlayerSong(path, true)（原 plList.onclick 委托）；清空/关闭按钮照抄 initPlaybar。
// 刷新按钮：Vue 响应式下列表始终最新，保留按钮但为无操作（原语义=重渲染）。
import { computed } from 'vue'
import { usePlayerStore } from '../stores/player.js'
import { fmtAudioTime } from '../utils/format.js'

const playerStore = usePlayerStore()

const rows = computed(() => playerStore.queue.map((it, i) => ({
  i, path: it.path, title: it.title, sub: it.artist + (it.album ? (' · ' + it.album) : ''),
  cover: playerStore.playlistCover(it), hasCover: it.hasCover,
  active: !!(playerStore.data && playerStore.data.path === it.path),
  dur: fmtAudioTime(it.duration),
})))
</script>

<template>
  <div id="playlistPanel" class="playlist-panel" v-show="playerStore.playlistOpen">
    <div class="playlist-head">
      <span class="playlist-head-title">播放列表<em id="playlistCount">{{ playerStore.queue.length }}</em></span>
      <button title="刷新列表" aria-label="刷新列表"><i class="iconfont ri-refresh-line"></i></button>
      <button title="清空列表" aria-label="清空列表" @click="playerStore.queueClear()"><i class="iconfont ri-delete-bin-line"></i></button>
      <button title="关闭列表" aria-label="关闭列表" @click="playerStore.togglePlaylist(false)"><i class="iconfont ri-close-line"></i></button>
    </div>
    <div id="playlistList" class="playlist-list">
      <div v-if="!rows.length" class="playlist-empty">暂无歌曲，播放后歌曲会自动加入列表</div>
      <div v-for="r in rows" :key="r.i" class="playlist-row" :class="{ active: r.active }" :data-path="r.path" @click="playerStore.switchSong(r.path, true)">
        <div class="pl-cover">
          <img v-if="r.hasCover" :src="r.cover" alt="cover" loading="lazy">
          <i v-else class="iconfont ri-music-2-fill"></i>
        </div>
        <div class="pl-main">
          <div class="pl-title">{{ r.title }}</div>
          <div class="pl-sub">{{ r.sub }}</div>
        </div>
        <span v-if="r.active" class="pl-playing"><i class="iconfont ri-play-fill"></i></span>
        <span class="pl-dur">{{ r.dur }}</span>
      </div>
    </div>
  </div>
</template>