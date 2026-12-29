<script setup>
// 回收站弹窗（原 web.go openTrashModal/trashFetch/renderTrashShell/renderTrashList js:7692-7840 移植）。
// 确认/提示/刷新逻辑全部在 stores/trash.js，本组件只做模板绑定与 300ms 搜索防抖。

import { ref, computed } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useTrashStore } from '../stores/trash.js'
import { trashCanPlay } from '../stores/trash.js'
import { usePlayerStore } from '../stores/player.js'
import { fmtBytes } from '../utils/format.js'

const trashStore = useTrashStore()
const playerStore = usePlayerStore()

// 原 trashTimer 300ms 防抖（js:7727-7733）+ Escape 清空
const searchTimer = ref(null)
function clearTrashSearch() {
  if (!trashStore.query) return
  trashStore.query = ''
  onSearchInput()
}
function onSearchInput() {
  if (searchTimer.value) clearTimeout(searchTimer.value)
  searchTimer.value = setTimeout(() => {
    searchTimer.value = null
    trashStore.trashFetch(1)
  }, 300)
}
function onSearchKeydown(ev) {
  if (ev && ev.key === 'Escape') {
    if (searchTimer.value) { clearTimeout(searchTimer.value); searchTimer.value = null }
    trashStore.query = ''
    trashStore.trashFetch(1)
  }
}
function prevPage() { if (trashStore.currentPage > 1) trashStore.trashFetch(trashStore.currentPage - 1) }
function nextPage() { if (trashStore.totalPages && trashStore.currentPage < trashStore.totalPages) trashStore.trashFetch(trashStore.currentPage + 1) }

function fmtWhen(m) { return new Date((m.mtime || 0) * 1000).toLocaleString() }

const summaryText = computed(() => {
  const j = trashStore.lastData || {}
  const q = String(trashStore.query || '').trim()
  const matched = Number(j.matched_total || (j.entries || []).length)
  const tf = Number(j.total_files || 0)
  const tb = Number(j.total_bytes || 0)
  return q ? ('匹配 ' + matched + ' 个文件 · 共 ' + tf + ' 个 · ' + fmtBytes(tb)) : ('共 ' + tf + ' 个文件 · ' + fmtBytes(tb))
})
const pageInfoText = computed(() => {
  const j = trashStore.lastData || {}
  const items = j.entries || []
  const page = Number(j.page || 1), tp = Number(j.total_pages || 0)
  return tp ? ('第 ' + page + ' / ' + tp + ' 页 · 本页 ' + items.length + ' 个') : ('共 ' + items.length + ' 个')
})
const emptyText = computed(() => {
  const q = String(trashStore.query || '').trim()
  return q ? ('没有匹配“' + q + '”的文件') : '回收站是空的'
})

function onPreview(path) { if (path) playerStore.openSong(path) }
function onRestore(path) { trashStore.restore([path]) }
function onPurge(path) { if (path) trashStore.purge([path]) }
</script>

<template>
  <ModalShell :open="trashStore.open" title="回收站" overlay-class="modal-trash" @close="trashStore.closeModal()">
    <template #body>
      <div class="trash-sticky">
        <div class="hist-toolbar">
          <div class="hist-search-wrap">
            <input id="trashSearch" class="hist-search" placeholder="搜索文件名 / 原路径..." v-model="trashStore.query" @input="onSearchInput()" @keydown="onSearchKeydown($event)" @keydown.esc="clearTrashSearch">
            <button v-if="trashStore.query" class="search-clear-btn hist-search-clear" type="button" title="清空搜索" aria-label="清空搜索" @click="clearTrashSearch"><i class="iconfont ri-close-line"></i></button>
          </div>
          <button id="trashRestoreAllBtn" :disabled="!!trashStore.actionBusy || trashStore.loading" :aria-busy="trashStore.actionBusy==='restoreAll'" @click="trashStore.restoreAll()"><span v-if="trashStore.actionBusy==='restoreAll'" class="ma-spinner"></span><i v-else class="iconfont ri-rotate-ccw-line"></i> {{ trashStore.actionBusy==='restoreAll' ? '恢复中...' : '全部恢复' }}</button>
          <button id="trashEmptyBtn" class="danger" :disabled="!!trashStore.actionBusy || trashStore.loading" :aria-busy="trashStore.actionBusy==='empty'" @click="trashStore.empty()"><span v-if="trashStore.actionBusy==='empty'" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i> {{ trashStore.actionBusy==='empty' ? '清空中...' : '清空回收站' }}</button>
          <button id="trashRefreshBtn" :disabled="trashStore.loading || !!trashStore.actionBusy" :aria-busy="trashStore.loading" @click="trashStore.trashFetch()"><span v-if="trashStore.loading" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> 刷新</button>
        </div>
        <div class="hist-toolbar trash-pager">
          <button type="button" id="trashPrevBtn" :disabled="trashStore.currentPage <= 1 || trashStore.loading" @click="prevPage()"><i class="iconfont ri-arrow-left-line"></i> 上一页</button>
          <span class="muted" id="trashPageInfo" style="font-size:12px">{{ pageInfoText }}</span>
          <button type="button" id="trashNextBtn" :disabled="trashStore.totalPages <= 0 || trashStore.currentPage >= trashStore.totalPages || trashStore.loading" @click="nextPage()">下一页 <i class="iconfont ri-arrow-left-line fn-icon-flip"></i></button>
          <span class="muted" id="trashSummary" style="font-size:12px">{{ summaryText }}</span>
        </div>
      </div>
      <div id="trashListBox" class="hist-list">
        <Loading v-if="trashStore.loading && !trashStore.entries.length">正在加载回收站...</Loading>
        <div class="fn-error" v-else-if="trashStore.loadError">加载回收站失败: {{ trashStore.loadError }}</div>
        <div class="fn-empty" v-else-if="!trashStore.entries.length">{{ emptyText }}</div>
        <template v-else>
          <div v-for="(m, k) in trashStore.entries" :key="k" class="hist-card">
            <div class="hist-card-top">
              <span class="hist-type"><i class="iconfont ri-delete-bin-line"></i>已移入回收站</span>
              <span class="hist-time">{{ fmtWhen(m) }}</span>
              <span class="muted" style="font-size:12px">{{ fmtBytes(m.size || 0) }}</span>
              <button v-if="trashCanPlay(m.path || '')" class="hist-undo-btn" title="播放该文件" :disabled="playerStore.openingPath === (m.path || '')" :aria-busy="playerStore.openingPath === (m.path || '')" @click="onPreview(m.path || '')"><span v-if="playerStore.openingPath === (m.path || '')" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放</button>
              <button class="hist-undo-btn" :disabled="!!trashStore.actionBusy" :aria-busy="trashStore.restoreBusyPath === (m.path || '')" @click="onRestore(m.path || '')"><span v-if="trashStore.restoreBusyPath === (m.path || '')" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> {{ trashStore.restoreBusyPath === (m.path || '') ? '恢复中...' : '恢复' }}</button>
              <button class="danger" title="彻底删除该文件（不可恢复）" :disabled="!!trashStore.actionBusy" @click="onPurge(m.path || '')"><span v-if="trashStore.actionBusy === 'purge'" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i> 彻底删除</button>
            </div>
            <div class="hist-path">原位置: {{ m.orig_path || '' }}</div>
            <div class="hist-path" style="color:var(--muted)">回收站: {{ m.path || '' }}</div>
          </div>
        </template>
      </div>
    </template>
  </ModalShell>
</template>