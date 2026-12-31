<script setup>
// 播放器弹窗（原 internal/app/web.go renderPlayerView js:5317-5563 + renderPlayerStateView js:5060-5065 移植）。
// .player-modal > .player-box#playerBody；拖拽手柄 .player-topbar（useModalDrag 全局委托已覆盖）。
// 三态：loadingText（加载态）/ errorText（错误态）/ data（完整视图）。
// 歌词行点击跳时间、自动居中滚动（lyricScrollTick 驱动）、手动滚动暂停跟随（停止滚动 5s 后自动交还自动控制）。
import { ref, computed, watch, onBeforeUnmount } from 'vue'
import { usePlayerStore } from '../stores/player.js'
import { useFnMusicStore } from '../stores/fnmusic.js'
import { raiseModalOverlay, resetDragOnShow } from '../composables/useModalDrag.js'
import { fmtAudioTime } from '../utils/format.js'
import { base } from '../api/client.js'

const playerStore = usePlayerStore()
const fnStore = useFnMusicStore()

const lyricContainer = ref(null) // #playerLyrics 滚动容器
const seekInput = ref(null) // #playerSeek range 元素（读取 DOM 计算滚动目标）

const bgStyle = computed(() => {
  if (!playerStore.hasCover) return ''
  return "background-image:url('" + playerStore.coverSrc + "')"
})
const bgClass = computed(() => playerStore.hasCover ? 'player-bg' : 'player-bg fallback')
const fmtBadge = computed(() => {
  const s = (playerStore.data && playerStore.data.song) || {}
  return String(s.format || '').toUpperCase() || 'AUDIO'
})
const bitrateBadge = computed(() => {
  const d = playerStore.data || {}
  const b = d.previewBitrate || 96
  // 非安全环境/无 WebCodecs 时使用原生回退：直出原始文件或 MP3 转码流
  if (playerStore.playbackMode === 'native') {
    return playerStore.nativeRoute === 'mp3' ? (b + 'kbps MP3 转码') : '原生直出'
  }
  return b + 'kbps Opus'
})
const coverBadge = computed(() => playerStore.hasCover ? '有封面' : '无封面')
const lyricsBadge = computed(() => {
  const s = (playerStore.data && playerStore.data.song) || {}
  return s.hasLyrics ? '有歌词' : '无歌词'
})
const fnFavBadge = computed(() => {
  const p = playerStore.data && playerStore.data.path
  return p ? (playerStore.fnIsFavorite(p) ? '飞牛已收藏' : '飞牛未收藏') : ''
})
const lyricOffsetLabel = computed(() => {
  const off = Number((playerStore.data && playerStore.data.lyricOffset) || 0)
  return off === 0 ? '' : ((off > 0 ? '+' : '') + off.toFixed(1) + 's')
})
const curLabel = computed(() => fmtAudioTime(playerStore.curTime))
const durLabel = computed(() => fmtAudioTime(playerStore.playerDuration()))
const seekStyle = computed(() => '--seek-pct: ' + (parseFloat(playerStore.seekPct) / 10).toFixed(2) + '%')
const tagRows = computed(() => playerStore.tagRows())

// 打开时：重置拖拽偏移 + 抬高 z-index（原 openPlayer wasHidden → resetModalDrag/raiseModalOverlay）
watch(() => playerStore.open, (v) => {
  if (v && !playerStore.minimized) {
    const pm = document.getElementById('playerModal')
    const body = document.getElementById('playerBody')
    resetDragOnShow(body)
    raiseModalOverlay(pm)
    playerStore.warnIfInsecureContext() // 非安全环境自动使用原生回退播放，仅一次性非阻塞提示
  }
})

// 歌词自动滚动（原 updatePlayerLyricHighlight 滚动段 + playerLyricCenterScrollTarget）
let lastTick = 0
watch(() => playerStore.lyricScrollTick, (tick) => {
  if (tick === lastTick) return
  lastTick = tick
  autoScrollLyric()
})
function autoScrollLyric() {
  const lv = lyricContainer.value
  if (!lv || playerStore.lyricActive < 0) return
  const nodes = lv.querySelectorAll('.player-line')
  const target = playerStore.lyricCenterTarget(playerStore.lyricActive, nodes, lv.clientHeight)
  if (target < 0) return
  playerStore.beginAutoScroll()
  try { lv.scrollTo({ top: target, behavior: 'smooth' }) } catch (e) { lv.scrollTop = target }
}
function onLyricScroll() {
  const lv = lyricContainer.value
  if (!lv) return
  const nodes = lv.querySelectorAll('.player-line')
  const target = playerStore.lyricActive >= 0 && playerStore.lyricActive < nodes.length
    ? nodes[playerStore.lyricActive].offsetTop - lv.clientHeight / 2 + nodes[playerStore.lyricActive].clientHeight / 2
    : -1
  playerStore.onLyricManualScroll(lv.scrollTop, lv.clientHeight, Math.max(0, target))
}

// seek 滑杆（原 seek.oninput/onchange/pointerup 照抄）
function onSeekInput() {
  playerStore.beginSeek()
  const dur = playerStore.playerDuration()
  if (dur > 0) {
    const t = (parseFloat(seekInput.value.value) / 1000) * dur
    // cur 标签由 curTime 响应式渲染；此处仅触发进度更新
    playerStore.seekPct = seekInput.value.value
  }
}
function commitSeek() { playerStore.commitSeek(seekInput.value ? seekInput.value.value : playerStore.seekPct) }

function onLyricLineClick(ev) {
  const el = ev.target.closest('.player-line')
  if (!el) return
  const t = el.getAttribute('data-time')
  if (t === null) return
  playerStore.seekToLyric(t)
}

onBeforeUnmount(() => { /* 音频引擎由 store.init 创建并全局持有，组件卸载无需清理 */ })
</script>

<template>
  <div id="playerModal" class="player-modal" v-show="playerStore.open && !playerStore.minimized">
    <div class="player-box" id="playerBody">
      <!-- 加载态（原 renderPlayerStateView loadingHtml） -->
      <div v-if="playerStore.loadingText" class="player-view">
        <div class="player-overlay"></div>
        <button class="player-min-btn" title="最小化到底部状态条" aria-label="最小化" @click="playerStore.minimize()"><i class="iconfont ri-arrow-down-line"></i></button>
        <div class="player-topbar"><button title="关闭" aria-label="关闭" @click="playerStore.close()"><i class="iconfont ri-close-line"></i></button></div>
        <div class="player-state-box"><div class="ma-loading"><span class="ma-spinner"></span><span>{{ playerStore.loadingText }}</span></div></div>
      </div>
      <!-- 错误态（原 renderPlayerStateView player-error-text） -->
      <div v-else-if="playerStore.errorText" class="player-view">
        <div class="player-overlay"></div>
        <button class="player-min-btn" title="最小化到底部状态条" aria-label="最小化" @click="playerStore.minimize()"><i class="iconfont ri-arrow-down-line"></i></button>
        <div class="player-topbar"><button title="关闭" aria-label="关闭" @click="playerStore.close()"><i class="iconfont ri-close-line"></i></button></div>
        <div class="player-state-box"><div class="player-error-text">{{ playerStore.errorText }}</div></div>
      </div>
      <!-- 完整视图（原 renderPlayerView） -->
      <div v-else-if="playerStore.data" class="player-view">
        <div :class="bgClass" :style="bgStyle"></div>
        <div class="player-overlay"></div>
        <button class="player-min-btn" title="最小化到底部状态条" aria-label="最小化" @click="playerStore.minimize()"><i class="iconfont ri-arrow-down-line"></i></button>
        <div class="player-topbar">
          <button v-if="playerStore.hasScrape" @click="playerStore.scrapeIntoPlayer('all')"><i class="iconfont ri-magic-line"></i> 刮削</button>
          <button v-if="playerStore.hasFn" class="fn-player-fav" :class="{ active: playerStore.fnIsFavorite(playerStore.data.path) }" :disabled="!!fnStore.fnFavBusy[playerStore.data.path]" :aria-busy="!!fnStore.fnFavBusy[playerStore.data.path]" title="收藏 / 取消收藏到飞牛音乐" @click="playerStore.fnToggleFavorite(playerStore.data.path)">
            <span v-if="fnStore.fnFavBusy[playerStore.data.path]" class="ma-spinner"></span>
            <template v-else>{{ playerStore.fnIsFavorite(playerStore.data.path) ? '♥ 已收藏' : '♡ 收藏' }}</template>
          </button>
          <button class="player-delete-btn" title="删除当前音频文件" :disabled="playerStore.deleteBusy" :aria-busy="playerStore.deleteBusy" @click="playerStore.deleteCurrent()"><span v-if="playerStore.deleteBusy" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i> {{ playerStore.deleteBusy ? '删除中...' : '删除' }}</button>
          <button v-if="playerStore.canSave" class="save-scrape" :disabled="playerStore.saveBusy" @click="playerStore.savePlayerData()">
            <span v-if="playerStore.saveBusy" class="ma-spinner"></span>
            <template v-else><i class="iconfont ri-save-line"></i> 保存</template>
            <span v-if="playerStore.saveBusy"> 保存中</span>
          </button>
          <button v-if="playerStore.canSave" class="player-cancel-btn" title="取消已加载的数据并恢复之前的内容" @click="playerStore.cancelPendingData()"><i class="iconfont ri-rotate-ccw-line"></i> 取消</button>
          <button title="关闭" aria-label="关闭" @click="playerStore.close()"><i class="iconfont ri-close-line"></i></button>
        </div>
        <div class="player-content">
          <div class="player-left">
            <div class="player-cover">
              <img v-if="playerStore.hasCover" :src="playerStore.coverSrc" alt="cover">
              <span v-else><i class="iconfont ri-music-2-fill"></i></span>
            </div>
            <div class="player-title">{{ playerStore.titleText }}</div>
            <div class="player-sub">{{ playerStore.artistText }} · {{ ((playerStore.data.song && playerStore.data.song.album) || playerStore.data.tag.album || '未知专辑') }}</div>
            <div class="player-badges">
              <span class="player-badge">{{ fmtBadge }}</span>
              <span class="player-badge">{{ bitrateBadge }}</span>
              <span class="player-badge">{{ coverBadge }}</span>
              <span class="player-badge">{{ lyricsBadge }}</span>
              <span v-if="playerStore.hasFn" class="player-badge fn-player-fav-badge">{{ fnFavBadge }}</span>
            </div>
            <div class="player-progress">
              <input ref="seekInput" type="range" id="playerSeek" min="0" max="1000" step="1" :value="playerStore.seekPct" :style="seekStyle"
                @input="onSeekInput" @change="commitSeek" v-on:pointerup="commitSeek" v-on:pointercancel="commitSeek">
              <div class="player-times"><span id="playerCur">{{ curLabel }}</span><span id="playerDur">{{ durLabel }}</span></div>
            </div>
            <div class="player-controls">
              <button :disabled="!playerStore.prevPath || !!playerStore.openingPath" :aria-busy="playerStore.openingPath === playerStore.prevPath" title="上一首" @click="playerStore.prevPath && playerStore.switchSong(playerStore.prevPath)"><span v-if="playerStore.openingPath === playerStore.prevPath" class="ma-spinner"></span><i v-else class="iconfont ri-skip-back-fill"></i></button>
              <button title="后退 10 秒" @click="playerStore.seekBy(-10)"><i class="iconfont ri-replay-10-line"></i></button>
              <button class="play-btn" title="播放/暂停" :disabled="playerStore.loading || !!playerStore.openingPath" :aria-busy="playerStore.loading || !!playerStore.openingPath" @click="playerStore.togglePlay()">
                <span v-if="playerStore.loading || !!playerStore.openingPath" class="ma-spinner"></span>
                <i v-else :class="playerStore.paused ? 'iconfont ri-play-fill' : 'iconfont ri-pause-fill'"></i>
              </button>
              <button title="前进 10 秒" @click="playerStore.seekBy(10)"><i class="iconfont ri-forward-10-line"></i></button>
              <button :disabled="!playerStore.nextPath || !!playerStore.openingPath" :aria-busy="playerStore.openingPath === playerStore.nextPath" title="下一首" @click="playerStore.nextPath && playerStore.switchSong(playerStore.nextPath)"><span v-if="playerStore.openingPath === playerStore.nextPath" class="ma-spinner"></span><i v-else class="iconfont ri-skip-forward-fill"></i></button>
              <span class="player-volume"><i class="iconfont ri-volume-up-line"></i>
                <input type="range" id="playerVol" min="0" max="1" step="0.05" :value="playerStore.volume" @input="playerStore.setVolume($event.target.value)">
              </span>
            </div>
            <div class="player-hint" id="playerHint">{{ playerStore.hint }}</div>
          </div>
          <div class="player-right">
            <div class="player-tabs">
              <button id="tabLyricsBtn" :class="{ active: playerStore.tab === 'lyrics' }" @click="playerStore.setTab('lyrics')"><i class="iconfont ri-file-text-line"></i> 歌词</button>
              <button id="tabTagsBtn" :class="{ active: playerStore.tab === 'tags' }" @click="playerStore.setTab('tags')"><i class="iconfont ri-price-tag-3-line"></i> 标签</button>
            </div>
            <div class="player-lyric-area" v-show="playerStore.tab === 'lyrics'">
              <div id="playerLyrics" ref="lyricContainer" class="player-lyrics" :class="{ 'has-timed': playerStore.hasTimedLyrics, hidden: playerStore.tab !== 'lyrics' }" @click="onLyricLineClick" @scroll.passive="onLyricScroll">
                <div v-if="!playerStore.lyrics.length" class="muted">暂无歌词（可在编辑页手动填写或刮削获取）</div>
                <div v-for="(ln, i) in playerStore.lyrics" :key="i" class="player-line" :class="{ timed: ln.time !== null, active: i === playerStore.lyricActive }"
                  :data-time="ln.time !== null ? String(ln.time) : null">{{ ln.text || '♪' }}</div>
              </div>
              <div v-if="playerStore.hasTimedLyrics" class="player-lyric-tools">
                <button title="歌词延后 0.5 秒" aria-label="歌词延后 0.5 秒" @click="playerStore.adjustLyricOffset(0.5)"><i class="iconfont ri-arrow-up-line"></i></button>
                <button title="歌词提前 0.5 秒" aria-label="歌词提前 0.5 秒" @click="playerStore.adjustLyricOffset(-0.5)"><i class="iconfont ri-arrow-down-line"></i></button>
                <span class="player-lyric-offset-label">{{ lyricOffsetLabel }}</span>
              </div>
            </div>
            <div id="playerTags" class="player-tags" v-show="playerStore.tab === 'tags'">
              <div v-for="(r, i) in tagRows" :key="i" class="player-tag" :class="{ full: r.full }">
                <div class="k">{{ r.k }}</div>
                <div class="v">{{ r.v }}</div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>