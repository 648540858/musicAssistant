<script setup>
// 单张歌曲卡片（原 buildCard js:3894-3945 移植）。
// 封面：hasCover 时先显示 .cover-loading 占位动画，img 加载完成则移除；失败/无封面显示 .cover-placeholder 图标。
// 脚部按钮按任务规格：播放 / 编辑 / 刮削 / 下载（原版脚部为收藏/加入歌单/下载/编辑/删除，差异见交付说明）。
import { ref, computed } from 'vue'
import { base } from '../api/client.js'

const props = defineProps({
  song: { type: Object, required: true },
  selected: { type: Boolean, default: false },
})
const emit = defineEmits(['select', 'play', 'edit', 'scrape'])

// 封面状态：loading（占位动画）→ ok（图片已加载）；empty/error → 图标占位
const coverState = ref(props.song.hasCover ? 'loading' : 'empty')
const coverSrc = computed(() =>
  base + '/api/cover?path=' + encodeURIComponent(props.song.path || '') + '&t=' + encodeURIComponent(String(props.song.updated || '0'))
)
const fmtLabel = computed(() => String(props.song.format || 'audio').toUpperCase())

function onCoverLoad() { coverState.value = 'ok' }
function onCoverError() { coverState.value = 'error' }

const title = String(props.song.title || '').trim()
const artistRaw = String(props.song.artist || '').trim()
const artistMissing = props.song.unknownArtist || !artistRaw || artistRaw === '未知歌手'
const albumMissing = !String(props.song.album || '').trim()
const yearMissing = !String(props.song.year || '').trim()

// 原 initCardDelegation（js:4088-4110）：点击按钮/链接等交互元素时不触发卡片选中
function onCardClick(ev) {
  if (ev.target.closest && ev.target.closest('button,a,input,select,textarea,label')) return
  emit('select', props.song.path || '')
}

// 下载：直接触发浏览器下载（原为 <a download>，见交付说明差异②）
function onDownload() {
  window.location.href = base + '/api/download?path=' + encodeURIComponent(props.song.path || '')
}
</script>

<template>
  <div class="card" :class="{ selected }" :title="song.path || ''" :data-path="song.path || ''" @click="onCardClick">
    <div class="card-cover">
      <template v-if="song.hasCover && coverState !== 'error'">
        <span v-if="coverState === 'loading'" class="cover-loading"><span class="ma-spinner"></span></span>
        <img :src="coverSrc" loading="lazy" decoding="async" :alt="title || 'cover'" :data-fmt="fmtLabel" @load="onCoverLoad" @error="onCoverError" />
      </template>
      <span v-else class="cover-placeholder"><i class="iconfont ri-music-2-fill"></i></span>
      <span class="fmt-pill">{{ fmtLabel }}</span>
      <span v-if="song.hasLyrics" class="lyrics-pill"><i class="iconfont ri-file-text-line"></i> 歌词</span>
      <span v-else class="lyrics-pill no-lyrics">无歌词</span>
      <button class="cover-play-btn" type="button" title="播放" @click.stop="emit('play', song.path || '')"><i class="iconfont ri-play-fill"></i></button>
    </div>
    <div class="card-info">
      <div class="ti" :class="{ missing: !title }">{{ title || '(无标题)' }}</div>
      <div class="ar" :class="{ missing: artistMissing }">{{ artistMissing ? '未知歌手' : props.song.artist }}</div>
      <div class="al" :class="{ missing: albumMissing }">{{ albumMissing ? '未知专辑' : props.song.album }}</div>
      <div class="yr" :class="{ missing: yearMissing }">{{ yearMissing ? '未知年份' : props.song.year }}</div>
      <div class="card-foot">
        <button class="play-btn" type="button" title="播放" @click.stop="emit('play', song.path || '')"><i class="iconfont ri-play-fill"></i></button>
        <button class="edit-btn" type="button" title="编辑" @click.stop="emit('edit', song.path || '')"><i class="iconfont ri-edit-line"></i></button>
        <button class="edit-btn" type="button" title="刮削" @click.stop="emit('scrape', song.path || '')"><i class="iconfont ri-magic-line"></i></button>
        <button class="download-btn" type="button" title="下载原始音频文件" @click="onDownload()"><i class="iconfont ri-download-2-line"></i></button>
      </div>
    </div>
  </div>
</template>
