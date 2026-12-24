<script setup>
// 应用根组件（.app-layout > .main-content 骨架照抄 internal/app/web.go body()）。
// 总装：曲库列表域 + 各弹窗/侧栏/播放器域组件全部挂载，入口事件接各 store。
// 编辑/刮削域（EditModal/ScrapeModal + edit/scrape store）已接入并通过 setPlayerHooks 装配跨域钩子。
import { onMounted } from 'vue'
import { installModalDrag } from './composables/useModalDrag.js'
import { initTheme } from './composables/useTheme.js'
import { statusText } from './composables/useToast.js'
import { useSongsStore } from './stores/songs.js'
import { usePlayerStore } from './stores/player.js'
import { useArtistStore } from './stores/artists.js'
import { useFolderStore } from './stores/folders.js'
import { useStatsStore } from './stores/stats.js'
import { useLogsStore } from './stores/logs.js'
import { useHistoryStore } from './stores/history.js'
import { useTrashStore } from './stores/trash.js'
import { useSettingsStore } from './stores/settings.js'
import { useOrganizeStore } from './stores/organize.js'
import { useDuplicatesStore } from './stores/duplicates.js'
import { useBatchTagStore } from './stores/batchTag.js'
import { useFnMusicStore } from './stores/fnmusic.js'
import ToastHost from './components/ToastHost.vue'
import AppDialog from './components/AppDialog.vue'
import GatewayAuthModal from './components/GatewayAuthModal.vue'
import AppHeader from './components/AppHeader.vue'
import AppToolbar from './components/AppToolbar.vue'
import SongCardList from './components/SongCardList.vue'
import ArtistSidebar from './components/ArtistSidebar.vue'
import FolderSidebar from './components/FolderSidebar.vue'
import FolderBackdrop from './components/FolderBackdrop.vue'
import PlayerModal from './components/PlayerModal.vue'
import Playbar from './components/Playbar.vue'
import PlaylistPanel from './components/PlaylistPanel.vue'
import StatsModal from './components/StatsModal.vue'
import LogsModal from './components/LogsModal.vue'
import HistoryModal from './components/HistoryModal.vue'
import TrashModal from './components/TrashModal.vue'
import OrganizeModal from './components/OrganizeModal.vue'
import DuplicatesModal from './components/DuplicatesModal.vue'
import BatchTagModal from './components/BatchTagModal.vue'
import SettingsModal from './components/SettingsModal.vue'
import FnMusicModal from './components/FnMusicModal.vue'
import FnConfigModal from './components/FnConfigModal.vue'
import EditModal from './components/EditModal.vue'
import ScrapeModal from './components/ScrapeModal.vue'
import { useEditStore } from './stores/edit.js'
import { useScrapeStore } from './stores/scrape.js'
import { setPlayerHooks } from './stores/player.js'

const songsStore = useSongsStore()
const playerStore = usePlayerStore()
const artistsStore = useArtistStore()
const foldersStore = useFolderStore()
const statsStore = useStatsStore()
const logsStore = useLogsStore()
const historyStore = useHistoryStore()
const trashStore = useTrashStore()
const settingsStore = useSettingsStore()
const organizeStore = useOrganizeStore()
const duplicatesStore = useDuplicatesStore()
const batchTagStore = useBatchTagStore()
const fnStore = useFnMusicStore()
const editStore = useEditStore()
const scrapeStore = useScrapeStore()

// 播放器跨域钩子（player.js:21-22 setPlayerHooks 消费点）：
// edit.isEditOpenFor/readEditFormTag/getCoverCandidate/refreshAfterPlayerScrape/closeEdit
// scrape.openScrapeResults；fn.isFavorite/toggleFavorite（收藏按钮）
setPlayerHooks({ edit: editStore, scrape: scrapeStore, fn: fnStore })

// 编辑入口（原歌曲卡片/目录树/统计明细点击 → openEditModal）
function editPath(p) { if (p) editStore.openEdit(p) }
// 刮削入口：照抄 player 预填模式，用列表缓存预填搜索表单，context='edit'（选中候选回填编辑表单）
function scrapePath(p) {
  const s = songsStore.getCachedSong(p) || {}
  scrapeStore.openScrapeResults(p, 'edit', {
    title: s.title || '', artist: s.artist || '', album: s.album || '',
    year: s.year || '', track: s.track || '', disc: s.disc || '',
  })
}
function playPath(path) { if (path) playerStore.openSong(path) }

onMounted(() => {
  initTheme()
  installModalDrag()
  songsStore.load() // 原 load()（js:3552）的首次加载部分
})
</script>

<template>
  <div class="app-layout">
    <div class="main-content">
      <AppHeader @toggle-artist-sidebar="artistsStore.toggleSidebar()" @toggle-folder-sidebar="foldersStore.toggleSidebar()" />
      <AppToolbar
        @batch="batchTagStore.openModal()"
        @organize="organizeStore.openModal()"
        @tools="duplicatesStore.open()"
        @fn="fnStore.openView()"
        @stats="statsStore.openStats()"
        @trash="trashStore.openModal()"
        @settings="settingsStore.open()" />
      <div id="status" class="status">{{ statusText }}</div>
      <SongCardList @play="playPath" @edit="editPath" @scrape="scrapePath" />
    </div>
  </div>
  <ArtistSidebar />
  <FolderSidebar @open-edit="editPath" />
  <FolderBackdrop />
  <PlayerModal />
  <Playbar />
  <PlaylistPanel />
  <StatsModal @play="playPath" @edit="editPath" />
  <LogsModal />
  <HistoryModal />
  <TrashModal />
  <OrganizeModal @close="organizeStore.closeModal()" />
  <DuplicatesModal @close="duplicatesStore.close()" @play="playPath" />
  <BatchTagModal @close="batchTagStore.closeModal()" />
  <SettingsModal />
  <FnMusicModal />
  <FnConfigModal />
  <EditModal />
  <ScrapeModal />
  <ToastHost />
  <AppDialog />
  <GatewayAuthModal />
</template>