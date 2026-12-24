<script setup>
// 遮罩层（原 #folderBackdrop，web.go body() 1923 + updateSideBackdrop js:3568）：
// 任一侧栏打开时显示；点击遮罩同时关闭两个侧栏（原 onclick 语义）。
// CSS 契约（global.css，禁改）：桌面端 display:none，移动端 media query 下
// .folder-backdrop:not(.hidden) 全屏遮罩——hidden 类语义照抄。
import { computed } from 'vue'
import { useFolderStore } from '../stores/folders.js'
import { useArtistStore } from '../stores/artists.js'

const folderStore = useFolderStore()
const artistStore = useArtistStore()

const hidden = computed(() => !(folderStore.open || artistStore.open))

function closeAll() {
  folderStore.closeSidebar()
  artistStore.closeSidebar()
}
</script>

<template>
  <div id="folderBackdrop" class="folder-backdrop" :class="{ hidden }" @click="closeAll"></div>
</template>