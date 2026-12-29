<script setup>
// 编辑弹窗（原 web.go renderEditModal js:4302-4368 + editInfoHtml js:4289 +
// openFnPlaylistPicker js:3496 移植；绑定 stores/edit.js）。
// DOM 结构/类名/文案照抄：edit-layout（edit-left 封面+信息 / edit-right 字段表单）+
// modal-actions fn-edit-actions（刮削补充/播放/收藏/加入歌单/scrapeHint）+
// modal-actions edit-bottom（删除文件/saveEditHint/取消/保存）。
// 歌单选择视图（view==='picker'）照抄 openFnPlaylistPicker——原码复用 #modal，
// 故本组件内视图切换而非独立弹窗。
import { ref, watch } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useEditStore, EDIT_FIELD_ROWS } from '../stores/edit.js'
import { useSongsStore } from '../stores/songs.js'
import { useFnMusicStore, fnCoverUrl } from '../stores/fnmusic.js'
import { usePlayerStore } from '../stores/player.js'

const editStore = useEditStore()
const songsStore = useSongsStore()
const fnStore = useFnMusicStore()
const playerStore = usePlayerStore()

// 封面加载状态（避免封面图片加载期间显示空白）
const coverImgLoading = ref(false)
const coverImgError = ref(false)
watch(() => editStore.coverImgSrc, (src) => {
  coverImgError.value = false
  coverImgLoading.value = !!src
}, { immediate: true })
function onCoverImgLoad() { coverImgLoading.value = false }
function onCoverImgError() { coverImgLoading.value = false; coverImgError.value = true }

// 封面文件选择（原 ed_coverFile.onchange js:4349-4353）
function onCoverFile(e) {
  const f = e.target.files && e.target.files[0]
  if (!f) return
  editStore.uploadCover(f)
}

// picker 视图「当前歌曲」文案（照抄 js:3502）
function pickerSongLabel() {
  const s = songsStore.getCachedSong(editStore.pickerPath) || {}
  return (s.title || editStore.pickerPath) + (s.artist ? (' · ' + s.artist) : '')
}
</script>

<template>
  <ModalShell :open="editStore.open" :title="editStore.view === 'picker' ? '添加到飞牛歌单' : '歌曲信息'" @close="editStore.closeEdit()">
    <template #body>
      <!-- 编辑视图（照抄 renderEditModal edit-layout） -->
      <div v-if="editStore.view === 'edit'" class="edit-layout">
        <div class="edit-left">
          <div class="edit-cover-wrap">
            <label class="edit-cover" id="ed_coverBox" for="ed_coverFile" title="点击选择封面图片">
              <img v-if="editStore.coverImgSrc && !coverImgError" id="ed_coverImg" :src="editStore.coverImgSrc" alt="cover" @load="onCoverImgLoad" @error="onCoverImgError">
              <div v-if="coverImgLoading" class="edit-cover-loading"><span class="ma-spinner"></span><span>加载封面...</span></div>
              <span v-else-if="!editStore.coverImgSrc || coverImgError" class="edit-cover-empty" id="ed_coverEmpty"><span>暂无封面</span><span class="edit-cover-upload">上传</span></span>
            </label>
            <button type="button" class="edit-reset-btn cover-reset-btn" data-reset-field="coverUrl" title="回滚为当前封面" aria-label="回滚封面为当前元数据" @click="editStore.resetField('coverUrl')"><i class="iconfont ri-rotate-ccw-line"></i></button>
          </div>
          <div class="edit-cover-hint muted">支持 JPG / PNG / GIF / WEBP / BMP · 最大 12MB；写入后可在操作历史中撤销</div>
          <input :key="editStore.coverInputKey" type="file" id="ed_coverFile" class="edit-cover-input" accept="image/jpeg,image/png,image/gif,image/webp,image/bmp" tabindex="-1" :disabled="editStore.coverUploading" @change="onCoverFile">
          <div class="edit-info">
            <div class="edit-info-row" v-for="[k, v] in editStore.infoRows" :key="k">
              <span class="edit-info-k">{{ k }}</span><span class="edit-info-v">{{ v }}</span>
            </div>
            <div class="edit-info-row">
              <span class="edit-info-k">文件位置：</span><span class="edit-info-v">{{ editStore.song.path || '' }}</span>
              <button type="button" class="edit-info-copy" id="editPathCopyBtn" title="复制文件路径" aria-label="复制文件路径" @click="editStore.copyPath()"><i class="iconfont ri-file-copy-2-line"></i></button>
            </div>
          </div>
        </div>
        <div class="edit-right">
          <div class="modal-actions fn-edit-actions">
            <button id="scrapeSuggestBtn" @click="editStore.scrapeIntoEdit()"><i class="iconfont ri-magic-line"></i> 刮削补充</button>
            <button id="playPreviewBtn" :disabled="playerStore.openingPath === editStore.path" :aria-busy="playerStore.openingPath === editStore.path" @click="editStore.playPreview()"><span v-if="playerStore.openingPath === editStore.path" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放</button>
            <button id="fnEditFavBtn" class="fn-fav-btn" :class="{ active: editStore.favActive }" :disabled="!!fnStore.fnFavBusy[editStore.path]" :aria-busy="!!fnStore.fnFavBusy[editStore.path]" :title="editStore.favActive ? '取消飞牛收藏' : '收藏到飞牛音乐'" @click="editStore.fnToggleFavorite()"><span v-if="fnStore.fnFavBusy[editStore.path]" class="ma-spinner"></span><template v-else><i class="iconfont" :class="editStore.favActive ? 'ri-heart-fill' : 'ri-heart-line'"></i> {{ editStore.favActive ? '已收藏到飞牛' : '收藏到飞牛' }}</template></button>
            <button id="fnEditPlaylistBtn" class="fn-addpl-btn" @click="editStore.openPlaylistPicker()"><i class="iconfont ri-play-list-add-line"></i> 加入飞牛歌单</button>
            <span id="scrapeHint" class="scrape-hint">{{ editStore.scrapeHint }}</span>
          </div>
          <div class="edit-field" v-for="[key, label] in EDIT_FIELD_ROWS" :key="key">
            <span class="edit-k">{{ label }}</span>
            <input type="text" :id="'ed_' + key" v-model="editStore.fields[key]">
            <button type="button" class="edit-reset-btn" :data-reset-field="key" title="重置为当前元数据" :aria-label="'重置' + label + '为当前元数据'" @click="editStore.resetField(key)"><i class="iconfont ri-rotate-ccw-line"></i></button>
          </div>
          <div class="edit-field edit-field-area">
            <span class="edit-k" id="ed_lyricsLabel">{{ editStore.lyricsLabel }}</span>
            <textarea id="ed_lyrics" v-model="editStore.fields.lyrics" :placeholder="editStore.lyricsPlaceholder"></textarea>
            <button type="button" class="edit-reset-btn" data-reset-field="lyrics" title="重置为当前元数据" aria-label="重置歌词为当前元数据" @click="editStore.resetField('lyrics')"><i class="iconfont ri-rotate-ccw-line"></i></button>
          </div>
          <div class="edit-field">
            <span class="edit-k">封面 URL</span>
            <input type="text" id="ed_coverUrl" v-model="editStore.fields.coverUrl" placeholder="留空不改封面">
            <button type="button" class="edit-reset-btn" data-reset-field="coverUrl" title="重置为当前元数据" aria-label="重置封面URL为当前元数据" @click="editStore.resetField('coverUrl')"><i class="iconfont ri-rotate-ccw-line"></i></button>
          </div>
          <div v-if="editStore.canRepair" class="repair-file-hint">
            <i class="iconfont ri-information-line"></i>
            该文件容器无法写入标签，但音频可解码。可点击“修复文件”重新封装为 FLAC 并写入当前信息；原文件会备份到回收站。
          </div>
          <div class="modal-actions edit-bottom">
            <button class="danger" id="deleteSongBtn" title="删除音频文件" :disabled="editStore.deleteBusy" :aria-busy="editStore.deleteBusy" @click="editStore.deleteSong()"><span v-if="editStore.deleteBusy" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i> {{ editStore.deleteBusy ? '删除中...' : '删除文件' }}</button>
            <span id="saveEditHint" class="scrape-hint">{{ editStore.saveHint }}</span>
            <span style="margin-left:auto"></span>
            <button v-if="editStore.canRepair" id="repairFileBtn" :disabled="editStore.repairBusy || editStore.saveBusy" :aria-busy="editStore.repairBusy" @click="editStore.repairFile()">
              <template v-if="editStore.repairBusy"><span class="ma-spinner"></span> 修复中...</template>
              <template v-else><i class="iconfont ri-magic-line"></i> 修复文件</template>
            </button>
            <button id="closeEditBtn" @click="editStore.closeEdit()">取消</button>
            <button id="saveEditBtn" class="primary" :disabled="editStore.saveBusy || editStore.repairBusy" @click="editStore.saveEdit()">
              <template v-if="editStore.repairBusy"><span class="ma-spinner"></span> 修复中...</template>
              <template v-else-if="editStore.saveBusy"><span class="ma-spinner"></span> 保存中...</template>
              <template v-else><i class="iconfont ri-save-line"></i> 保存</template>
            </button>
          </div>
        </div>
      </div>
      <!-- 歌单选择视图（照抄 openFnPlaylistPicker js:3496-3545） -->
      <div v-else>
        <Loading v-if="editStore.pickerLoading" text="加载歌单..." />
        <template v-else-if="editStore.pickerError">
          <div class="fn-error">加载歌单失败: {{ editStore.pickerError }}</div>
          <div class="modal-actions">
            <button id="fnRetryPickBtn" @click="editStore.openPlaylistPicker()">重试</button>
            <button id="fnCfgBtn3" @click="fnStore.openConfig()">配置账号</button>
          </div>
        </template>
        <template v-else>
          <div class="fn-pl-form">
            <input id="fnNewPlName2" v-model="editStore.pickerName" placeholder="新建歌单并添加" maxlength="100">
            <button class="primary" id="fnCreatePlBtn2" :disabled="editStore.pickerCreating" :aria-busy="editStore.pickerCreating" @click="editStore.pickerCreateAndAdd()"><span v-if="editStore.pickerCreating" class="ma-spinner"></span> {{ editStore.pickerCreating ? '创建中...' : '新建并添加' }}</button>
          </div>
          <div class="fn-config-note" style="margin-bottom:8px">当前歌曲：{{ pickerSongLabel() }}</div>
          <div v-if="!editStore.pickerPlaylists.length" class="fn-empty">还没有歌单，可先在上方新建一个</div>
          <div v-else>
            <div class="fn-pick-card" :class="{ adding: editStore.pickerAddingGuid === pl.guid }" v-for="pl in editStore.pickerPlaylists" :key="pl.guid" @click="editStore.pickerAddTo(pl.guid)">
              <div class="fn-pl-cover">
                <img v-if="pl.coverId" :src="fnCoverUrl(pl.coverId, 160)" alt="">
                <i v-else class="iconfont ri-music-2-fill"></i>
              </div>
              <div class="fn-pl-main"><div class="fn-pl-name">{{ pl.name || '未命名歌单' }}</div><div class="fn-pl-meta">{{ pl.trackCount || 0 }} 首歌曲</div></div>
              <button class="fn-pick-add" type="button" @click.stop="editStore.pickerAddTo(pl.guid)">
                <template v-if="editStore.pickerAddingGuid === pl.guid"><span class="ma-spinner"></span> 添加中...</template>
                <template v-else>加入</template>
              </button>
            </div>
          </div>
        </template>
      </div>
    </template>
  </ModalShell>
</template>