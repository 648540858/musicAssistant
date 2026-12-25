<script setup>
// 文件夹浏览侧栏（原 internal/app/web.go body() 1910-1913 DOM + js:6651-6850 逻辑移植）。
// 目录/面包屑点击 → loadPath(applyFilter=true)；歌曲点击 → emit('open-edit', path)
// （原 openEditFromFolder js:6842 = 打开编辑弹窗；edit 域由并行 worker 移植，接线在 App.vue）。
// 增量加载：滚动监听（bindScroll，600px 阈值 + rAF 节流）+ 200/页，提示文案照抄。
import { ref, computed, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'
import Loading from './Loading.vue'
import { fmtBytes } from '../utils/format.js'
import { useFolderStore } from '../stores/folders.js'

const emit = defineEmits(['open-edit'])
const folderStore = useFolderStore()
const listRef = ref(null)
let unbindScroll = null

// 原 folderRowHtml 文件行 meta：artist / album / FORMAT / fmtBytes(size)，' · ' 连接
function rowMeta(e) {
  const meta = []
  if (e.artist) meta.push(String(e.artist))
  if (e.album) meta.push(String(e.album))
  if (e.format) meta.push(String(e.format).toUpperCase())
  if (Number(e.size) > 0) meta.push(fmtBytes(Number(e.size)))
  return meta.join(' · ')
}

// 原 renderFolderList 空判定：!folderTotal && folderTotalDirs<=0 → 空文案
const isEmpty = computed(() => !folderStore.total && folderStore.totalDirs <= 0)

// 原 updateFolderLoadHint（js:6806）文案照抄
const loadHint = computed(() => {
  if (folderStore.hasMore) return '继续滚动加载更多…（已加载 ' + folderStore.entries.length + ' / ' + folderStore.total + '）'
  if (folderStore.total > 0) return '共 ' + folderStore.total + ' 项'
  return ''
})

const dirRows = computed(() => folderStore.entries.slice(0, Math.min(folderStore.entries.length, folderStore.totalDirs)))
const fileRows = computed(() => {
  if (folderStore.totalDirs >= folderStore.total) return []
  return folderStore.entries.slice(folderStore.totalDirs)
})
const showFileSection = computed(() => folderStore.totalDirs < folderStore.total && folderStore.entries.length > folderStore.totalDirs)

// 原面包屑/目录行点击：loadFolder(path, true)（应用筛选 + 重载主列表）；记录当前滚动位置供 goBack 还原
function listScrollTop() {
  return listRef.value ? listRef.value.scrollTop : 0
}
function onCrumbClick(path) {
  folderStore.loadPath(path, true, { scrollTop: listScrollTop() })
}
function onDirClick(path) {
  folderStore.loadPath(path, true, { scrollTop: listScrollTop() })
}
function onSongClick(path) {
  emit('open-edit', path) // 原 openEditFromFolder：打开编辑弹窗
}

// goBack 滚动还原（原 loadFolder opts.restoreScrollTop）：entries 替换后还原 scrollTop
watch(() => folderStore.entries, () => {
  const top = folderStore.consumeRestoreScroll()
  if (top !== null && top !== undefined) {
    nextTick(() => {
      if (listRef.value) listRef.value.scrollTop = top
    })
  }
})

onMounted(() => {
  unbindScroll = folderStore.bindScroll(listRef.value) // 原 scroll 监听 + rAF + scrollPending 节流
})
onBeforeUnmount(() => {
  if (unbindScroll) unbindScroll()
})
</script>

<template>
  <aside id="folderSidebar" class="folder-sidebar" :class="{ hidden: !folderStore.open }">
    <div class="folder-side-head">
      <span><i class="iconfont ri-folder-settings-line"></i> 文件浏览</span>
      <div class="folder-head-actions">
        <button id="folderBackBtn" class="folder-back-btn" title="返回上一个位置" :disabled="folderStore.navStack.length === 0 || folderStore.loading" :aria-busy="folderStore.loading" @click="folderStore.goBack()"><span v-if="folderStore.loading" class="ma-spinner"></span><i v-else class="iconfont ri-arrow-left-line"></i> 返回</button>
        <button id="folderCloseBtn" title="关闭" aria-label="关闭" @click="folderStore.closeSidebar()"><i class="iconfont ri-close-line"></i></button>
      </div>
    </div>
    <div id="folderBreadcrumb" class="folder-breadcrumb">
      <template v-for="(c, i) in folderStore.breadcrumbs" :key="c.path">
        <span v-if="i > 0" class="folder-crumb-sep">/</span>
        <button class="folder-crumb" :class="{ current: i === folderStore.breadcrumbs.length - 1 }" :data-folder-path="c.path" :disabled="i === folderStore.breadcrumbs.length - 1 || folderStore.loading" @click="onCrumbClick(c.path)">{{ c.name || '' }}</button>
      </template>
    </div>
    <div id="folderList" ref="listRef" class="folder-list">
      <Loading v-if="folderStore.loading" text="加载文件夹..." />
      <div v-else-if="folderStore.listError" class="warn" style="padding:10px;font-size:12px">{{ folderStore.listError }}</div>
      <div v-else-if="isEmpty" class="folder-empty">当前文件夹下没有内容</div>
      <template v-else>
        <div v-if="folderStore.totalDirs > 0" class="folder-section-title">文件夹 ({{ folderStore.totalDirs }})</div>
        <div
          v-for="e in dirRows"
          :key="e.path"
          class="folder-row"
          :data-folder-path="e.path"
          @click="onDirClick(e.path)"
        >
          <span class="f-icon"><i class="iconfont ri-folder-settings-line"></i></span>
          <div class="f-main"><div class="f-name">{{ e.name || '' }}</div></div>
        </div>
        <template v-if="showFileSection">
          <div class="folder-section-title">文件 ({{ folderStore.totalFiles }})</div>
          <div
            v-for="e in fileRows"
            :key="e.path"
            class="folder-row"
            :data-song-path="e.path"
            @click="onSongClick(e.path)"
          >
            <span class="f-icon"><i class="iconfont ri-music-2-fill"></i></span>
            <div class="f-main">
              <div class="f-name">{{ e.title || e.name || '' }}</div>
              <div v-if="rowMeta(e)" class="f-meta">{{ rowMeta(e) }}</div>
            </div>
          </div>
        </template>
        <div class="folder-load-hint" id="folderLoadHint">{{ loadHint }}</div>
      </template>
    </div>
  </aside>
</template>