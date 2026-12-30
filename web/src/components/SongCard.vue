<script setup>
// 单张歌曲卡片（原 buildCard js:3894-3945 移植）。
// 封面：hasCover 时先显示 .cover-loading 占位动画，img 加载完成则移除；失败/无封面显示 .cover-placeholder 图标。
// 脚部按钮照抄原版：收藏（fn-fav-btn）/ 加入歌单（fn-addpl-btn）/ 下载（download-btn）/ 编辑（edit-btn）/ 删除（edit-btn del-btn）。
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { api, json, base } from '../api/client.js'
import { setStatus } from '../composables/useToast.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { acquireCoverJob, observeVisibility } from '../composables/useCoverLoader.js'
import { useSongsStore } from '../stores/songs.js'
import { useFnMusicStore } from '../stores/fnmusic.js'
import { useEditStore } from '../stores/edit.js'
import { usePlayerStore } from '../stores/player.js'

const props = defineProps({
  song: { type: Object, required: true },
  selected: { type: Boolean, default: false },
})
const emit = defineEmits(['select', 'play', 'edit'])

const songsStore = useSongsStore()
const fnStore = useFnMusicStore()
const editStore = useEditStore()
const playerStore = usePlayerStore()
const deleting = ref(false)

const path = computed(() => props.song.path || '')
// 飞牛收藏状态（原 fnIsFavorite / refreshFnFavoriteUI 更新 .fn-fav-btn）
const favNow = computed(() => !!fnStore.isFavorite(path.value))

const cardEl = ref(null)
// 封面状态：loading（占位动画）→ ok（图片已加载）；empty/error → 图标占位
const coverState = ref(props.song.hasCover ? 'loading' : 'empty')
const coverSrc = computed(() =>
  base + '/api/cover?path=' + encodeURIComponent(props.song.path || '') + '&t=' + encodeURIComponent(String(props.song.updated || '0'))
)
// 仅当卡片进入视口附近且拿到并发槽位后才真正赋值给 <img>，避免滚动时堆积大量封面请求占满连接
const imgSrc = ref('')
let coverJob = null
let stopObserve = null
let visibleNow = false
const fmtLabel = computed(() => String(props.song.format || 'audio').toUpperCase())

function beginCoverJob() {
  if (!props.song.hasCover || coverState.value === 'ok' || coverState.value === 'error' || coverJob || !visibleNow) return
  coverState.value = 'loading'
  coverJob = acquireCoverJob(
    () => { imgSrc.value = coverSrc.value },
    () => { coverState.value = 'error'; imgSrc.value = ''; coverJob = null }
  )
}
function cancelCoverJob() {
  if (coverJob) {
    coverJob.release()
    coverJob = null
  }
}
function onCoverLoad() {
  coverState.value = 'ok'
  cancelCoverJob()
}
function onCoverError() {
  coverState.value = 'error'
  imgSrc.value = ''
  cancelCoverJob()
}
function resetCover() {
  cancelCoverJob()
  imgSrc.value = ''
  if (!props.song.hasCover) {
    coverState.value = 'empty'
    return
  }
  coverState.value = 'loading'
  beginCoverJob()
}

watch(() => [props.song.hasCover, coverSrc.value], () => {
  resetCover()
})

onMounted(() => {
  stopObserve = observeVisibility(cardEl.value, (isVisible) => {
    visibleNow = isVisible
    if (isVisible) beginCoverJob()
    else if (coverJob && !coverJob.started) cancelCoverJob()
  })
})

onBeforeUnmount(() => {
  if (stopObserve) stopObserve()
  stopObserve = null
  cancelCoverJob()
  imgSrc.value = ''
})

const title = String(props.song.title || '').trim()
const artistRaw = String(props.song.artist || '').trim()
const artistMissing = props.song.unknownArtist || !artistRaw || artistRaw === '未知歌手'
const albumMissing = !String(props.song.album || '').trim()
const yearMissing = !String(props.song.year || '').trim()

// 原 initCardDelegation：点击按钮/链接等交互元素时不触发卡片选中
function onCardClick(ev) {
  if (ev.target.closest && ev.target.closest('button,a,input,select,textarea,label')) return
  emit('select', props.song.path || '')
}

// 下载：原为 <a download>（照抄 buildCard bDl）
const downloadHref = computed(() => base + '/api/download?path=' + encodeURIComponent(path.value))

// 收藏（原 toggleFnFavorite js:2724；未配置时由 toggleFavorite 打开配置弹窗）
function onToggleFav() {
  if (!path.value) return
  songsStore.selectSong(path.value, false) // 原 delegation: act!=='play' && p → selectCard(p, false)
  fnStore.toggleFavorite(path.value)
}

// 加入歌单（原 openFnPlaylistPicker js:3504；未配置时打开配置弹窗）
function onAddPlaylist() {
  if (!path.value) return
  songsStore.selectSong(path.value, false)
  songsStore.cacheSong(path.value, props.song) // picker 视图「当前歌曲」文案取缓存（原 songCache[p]）
  editStore.openPlaylistPickerFor(path.value)
}

// 移入回收站（原 deleteCurrentSong js:4426）；确认框带「彻底删除」附加按钮（与 edit.js/player.js 同一提示）
async function onDelete() {
  const p = path.value
  if (!p || deleting.value) return
  const name = props.song.title || p
  songsStore.selectSong(p, false)
  const ok = await appConfirm('确认将“' + name + '”移入回收站？\n可在操作历史中撤销恢复。', {
    title: '删除文件',
    okText: '移入回收站',
    extraText: '彻底删除',
    extraDanger: true,
  })
  if (!ok) return
  const permanent = appDialogChecked()
  const focusPath = songsStore.pickSelectionBeforeDelete([p])
  deleting.value = true
  setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
  try {
    const r = await api('/api/delete?path=' + encodeURIComponent(p) + (permanent ? '&permanent=1' : ''), { method: 'POST' })
    const j = await json(r)
    if (!r.ok) throw new Error((j && j.error) || ('HTTP ' + r.status))
    songsStore.removeSongs([p]) // applyDeletedPaths
    setStatus((permanent ? '已彻底删除: ' : '已移入回收站: ') + p)
    if (focusPath && focusPath !== p) songsStore.selectSong(focusPath, true)
    else songsStore.selectSong('', false)
  } catch (e) {
    const msg = String((e && e.message) || e)
    setStatus('删除失败: ' + msg)
    appAlert('删除失败: ' + msg)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <div ref="cardEl" class="card" :class="{ selected }" :title="song.path || ''" :data-path="song.path || ''" @click="onCardClick">
    <div class="card-cover">
      <template v-if="song.hasCover && coverState !== 'error'">
        <span v-if="coverState === 'loading'" class="cover-loading"><span class="ma-spinner"></span></span>
        <img v-if="imgSrc" :src="imgSrc" loading="lazy" decoding="async" :alt="title || 'cover'" :data-fmt="fmtLabel" @load="onCoverLoad" @error="onCoverError" />
      </template>
      <span v-else class="cover-placeholder"><i class="iconfont ri-music-2-fill"></i></span>
      <span class="fmt-pill">{{ fmtLabel }}</span>
      <span v-if="song.hasLyrics" class="lyrics-pill"><i class="iconfont ri-file-text-line"></i> 歌词</span>
      <span v-else class="lyrics-pill no-lyrics">无歌词</span>
      <button class="cover-play-btn" type="button" title="播放" :disabled="playerStore.openingPath === path" :aria-busy="playerStore.openingPath === path" @click.stop="emit('play', song.path || '')"><span v-if="playerStore.openingPath === path" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i></button>
    </div>
    <div class="card-info">
      <div class="ti" :class="{ missing: !title }">{{ title || '(无标题)' }}</div>
      <div class="ar" :class="{ missing: artistMissing }">{{ artistMissing ? '未知歌手' : props.song.artist }}</div>
      <div class="al" :class="{ missing: albumMissing }">{{ albumMissing ? '未知专辑' : props.song.album }}</div>
      <div class="yr" :class="{ missing: yearMissing }">{{ yearMissing ? '未知年份' : props.song.year }}</div>
      <div class="card-foot">
        <button class="card-icon-btn card-fav-btn fn-fav-btn" :class="{ active: favNow }" type="button"
          :disabled="!!fnStore.fnFavBusy[path]" :aria-busy="!!fnStore.fnFavBusy[path]"
          :title="favNow ? '取消飞牛收藏' : '收藏到飞牛音乐'" @click.stop="onToggleFav()"><span v-if="fnStore.fnFavBusy[path]" class="ma-spinner"></span><i v-else class="iconfont" :class="favNow ? 'ri-heart-fill' : 'ri-heart-line'"></i></button>
        <button class="card-icon-btn fn-addpl-btn" type="button" title="添加到飞牛歌单" @click.stop="onAddPlaylist()"><i class="iconfont ri-play-list-add-line"></i></button>
        <a class="download-btn" :href="downloadHref" :download="song.title || 'song'" title="下载原始音频文件"><i class="iconfont ri-download-2-line"></i></a>
        <button class="edit-btn" type="button" title="编辑" @click.stop="emit('edit', song.path || '')"><i class="iconfont ri-edit-line"></i></button>
        <button class="edit-btn del-btn" type="button" :disabled="deleting" :aria-busy="deleting" title="移入回收站" @click.stop="onDelete()"><span v-if="deleting" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i></button>
      </div>
    </div>
  </div>
</template>
