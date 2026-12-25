<script setup>
// 底部播放状态条（原 internal/app/web.go body() playbar markup 1960-1975 + initPlaybar js:5280-5300 移植）。
// 互斥逻辑（原 updatePlaybar）：全屏播放窗展示时隐藏；最小化或无播放窗时才显示。
// 按钮：上一首/播放暂停/下一首 + 播放列表/恢复播放窗/停止关闭。
import { computed } from 'vue'
import { usePlayerStore } from '../stores/player.js'
import { fmtAudioTime } from '../utils/format.js'
import { base } from '../api/client.js'

const playerStore = usePlayerStore()

const pbCoverSrc = computed(() => {
  const d = playerStore.data || {}
  const s = d.song || {}
  return d.coverSrc || (base + '/api/cover?path=' + encodeURIComponent(d.path || playerStore.currentAudioPath) + '&t=' + (s.updated || Date.now()))
})
const pbHasCover = computed(() => playerStore.hasCover && !!playerStore.data)
const pbSub = computed(() => playerStore.artistText + (playerStore.albumText ? (' · ' + playerStore.albumText) : ''))
</script>

<template>
  <div id="playbar" class="playbar" v-show="playerStore.playbarVisible">
    <div class="playbar-controls">
      <button id="pbPrev" title="上一首" aria-label="上一首" :disabled="!playerStore.pbPrevPath || !!playerStore.openingPath" :aria-busy="playerStore.openingPath === playerStore.pbPrevPath" @click="playerStore.pbPrevPath && playerStore.switchSong(playerStore.pbPrevPath, true)"><span v-if="playerStore.openingPath === playerStore.pbPrevPath" class="ma-spinner"></span><i v-else class="iconfont ri-skip-back-fill"></i></button>
      <button id="pbPlayBtn" class="pb-play-btn" title="播放/暂停" aria-label="播放/暂停" :disabled="playerStore.loading || !!playerStore.openingPath" @click="playerStore.togglePlay()">
        <span v-if="playerStore.loading || !!playerStore.openingPath" class="ma-spinner"></span>
        <i v-else :class="playerStore.paused ? 'iconfont ri-play-fill' : 'iconfont ri-pause-fill'"></i>
      </button>
      <button id="pbNext" title="下一首" aria-label="下一首" :disabled="!playerStore.pbNextPath || !!playerStore.openingPath" :aria-busy="playerStore.openingPath === playerStore.pbNextPath" @click="playerStore.pbNextPath && playerStore.switchSong(playerStore.pbNextPath, true)"><span v-if="playerStore.openingPath === playerStore.pbNextPath" class="ma-spinner"></span><i v-else class="iconfont ri-skip-forward-fill"></i></button>
    </div>
    <div class="playbar-info">
      <div class="playbar-cover" id="pbCover">
        <img v-if="pbHasCover" :src="pbCoverSrc" alt="cover" loading="lazy">
        <i v-else class="iconfont ri-music-2-fill"></i>
      </div>
      <div class="playbar-text">
        <div class="pb-title" id="pbTitle">{{ playerStore.titleText }}</div>
        <div class="pb-sub" id="pbSub">{{ pbSub }}</div>
      </div>
    </div>
    <div class="playbar-actions">
      <button id="pbPlaylistBtn" title="播放列表" aria-label="播放列表" :aria-pressed="playerStore.playlistOpen ? 'true' : 'false'" @click="playerStore.togglePlaylist()"><i class="iconfont ri-play-list-add-line"></i></button>
      <button id="pbRestoreBtn" v-show="playerStore.minimized" title="恢复播放窗口" aria-label="恢复播放窗口" @click="playerStore.restore()"><i class="iconfont ri-arrow-up-line"></i></button>
      <button id="pbCloseBtn" title="停止并关闭播放" aria-label="停止并关闭播放" @click="playerStore.close()"><i class="iconfont ri-close-line"></i></button>
    </div>
  </div>
</template>