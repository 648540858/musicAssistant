<script setup>
// 飞牛音乐分栏管理器（原 web.go renderFnMusicManager js:2933-3017 + renderFnRightPane/renderFnSplitList/
// renderFnRightHead js:2436-2638 移植）。左侧：收藏置顶+歌单列表；右侧：选中项歌曲列表（分页+搜索）。
// 文件导入用隐藏 <input type=file> + FileReader（原 fnReadTextFile 照抄）。

import { ref, computed } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useFnMusicStore, fnTrackPlayPath } from '../stores/fnmusic.js'
import { base } from '../api/client.js'
import { fmtBytes, fmtAudioTime } from '../utils/format.js'
import { usePlayerStore } from '../stores/player.js'
import { appConfirm, appAlert } from '../composables/useDialog.js'
import { showToast as toastShow } from '../composables/useToast.js'

const fnStore = useFnMusicStore()
const playerStore = usePlayerStore()

const plImportFile = ref(null)
const favImportFile = ref(null)

// 原 fnReadTextFile js:2802-2809 照抄
function readTextFile(file, cb) {
  if (!file) return
  const reader = new FileReader()
  reader.onload = () => cb(String(reader.result || ''))
  reader.onerror = () => toastShow('读取备份文件失败')
  reader.readAsText(file)
}
function openFilePicker(which) {
  if (which === 'pl') { plImportFile.value.value = ''; plImportFile.value.click() }
  else { favImportFile.value.value = ''; favImportFile.value.click() }
}
function onPlImportChange() {
  const f = plImportFile.value && plImportFile.value.files && plImportFile.value.files[0]
  if (!f) return
  readTextFile(f, (text) => fnStore.importPlaylistsText(text))
}
function onFavImportChange() {
  const f = favImportFile.value && favImportFile.value.files && favImportFile.value.files[0]
  if (!f) return
  readTextFile(f, (text) => fnStore.importFavoritesText(text))
  if (fnStore.favBackupMsg) { /* 消息由 store 管理 */ }
}

// 新建歌单提示（原 fnOpenNewPlaylistPrompt js:2530-2541：独立弹窗→内联 mini 弹窗）
const newPlOpen = ref(false)
const newPlName = ref('')
function openNewPlaylistPrompt() { newPlOpen.value = true; newPlName.value = '' }
async function createNewPlaylist() {
  const name = String(newPlName.value || '').trim()
  if (!name) { toastShow('请输入歌单名称'); return }
  const pls = await fnStore.createPlaylist(name, '')
  if (pls) { newPlOpen.value = false; await fnStore.reloadManager() }
}

// 右侧搜索（原 fnRightSearch oninput js:2990-2996：按当前选中类型分流 + 页码归零；
// v-model 不支持三元绑定，故用 :value + @input 手动分流）
function onRightSearch(val) {
  if (fnStore.fnSelKind === 'fav') fnStore.fnFavQuery = val
  else fnStore.fnPlDetailQuery = val
  if (fnStore.fnSelKind === 'fav') { fnStore.fnFavPage = 0 } else { fnStore.fnPlDetailPage = 0 }
}

function pagerPrev() {
  if (fnStore.fnSelKind === 'fav') { if (fnStore.fnFavPage > 0) fnStore.fnFavPage-- }
  else if (fnStore.fnPlDetailPage > 0) fnStore.fnPlDetailPage--
}
function pagerNext() {
  const pages = fnStore.rightPages
  if (fnStore.fnSelKind === 'fav') { if (fnStore.fnFavPage < pages - 1) fnStore.fnFavPage++ }
  else if (fnStore.fnPlDetailPage < pages - 1) fnStore.fnPlDetailPage++
}

// 歌单删除确认（原 fnRightDelBtn js:2500-2510）
async function onDeletePlaylist() {
  const guid = fnStore.fnSelGuid
  const nm = String(fnStore.fnPlDetailInfo.name || '')
  if (!guid) return
  const ok = await appConfirm('确认删除飞牛歌单“' + nm + '”？\n删除后歌单内歌曲不会从曲库删除，但无法恢复该歌单。', { title: '删除歌单', danger: true, okText: '删除' })
  if (!ok) return
  await fnStore.deletePlaylist(guid, nm)
}

// 收藏移出确认（原 bindFnSectionDelegation data-fn-rmfav js:2604-2613）
async function onRemoveFavorite(t) {
  const ok = await appConfirm('确认取消收藏“' + (t.title || '(无标题)') + '”？', { title: '移出收藏', okText: '移出' })
  if (!ok) return
  await fnStore.removeFavorite(String(t.guid || ''), t.title)
}
// 歌单移出确认（原 data-fn-rm js:2614-2625）
async function onRemoveFromPlaylist(t) {
  const ok = await appConfirm('确认从歌单移除“' + (t.title || '(无标题)') + '”？', { title: '移出歌曲', okText: '移出' })
  if (!ok) return
  await fnStore.removeFromPlaylist(String(t.guid || ''))
}

// 行内播放（原 data-fn-play js:2599-2601：openPlayer(path)）
function onRowPlay(t) {
  const p = fnTrackPlayPath(t)
  if (p) playerStore.openSong(p)
}

const coverErrors = ref({})
function coverKey(t) { return fnTrackPlayPath(t) }
function rowHasCover(t) {
  const p = coverKey(t)
  return !!(p && t.localHasCover && !coverErrors.value[p])
}
function rowCoverUrl(t) {
  const p = coverKey(t)
  if (!p) return ''
  return base + '/api/cover?path=' + encodeURIComponent(p) + '&t=' + encodeURIComponent(String(t.localUpdated || 0))
}
function onRowCoverError(t) {
  const p = coverKey(t)
  if (p) coverErrors.value = { ...coverErrors.value, [p]: true }
}
const plHeaderCoverTrack = computed(() => {
  if (fnStore.fnSelKind !== 'pl') return null
  return (fnStore.fnPlDetailTracks || []).find((t) => rowHasCover(t)) || null
})

const headText = () => {
  const st = fnStore.fnStatus
  return st.configured ? ('飞牛音乐 · ' + (st.server_name || st.url || '') + ' · ' + (st.username || '')) : '飞牛音乐 · 尚未配置账号'
}
function rowSize(t) { return (t.size && Number(t.size) > 0) ? fmtBytes(Number(t.size)) : '—' }
function rowDur(t) { return fmtAudioTime(Number(t.duration) || 0) }
</script>

<template>
  <ModalShell :open="fnStore.managerOpen" title="飞牛音乐" overlay-class="modal" box-class="modal-fixed modal-fn" @close="fnStore.managerOpen = false">
    <template #body>
      <div v-if="fnStore.managerLoading" class="fn-manager-body"><div class="fn-loading"><span class="ma-spinner"></span> 加载飞牛音乐...</div></div>
      <div v-else-if="fnStore.managerError" class="fn-manager-body">
        <div class="fn-error">{{ fnStore.managerError }}</div>
        <div class="modal-actions">
          <button :disabled="fnStore.managerLoading" :aria-busy="fnStore.managerLoading" @click="fnStore.reloadManager()"><span v-if="fnStore.managerLoading" class="ma-spinner"></span> 重试</button>
          <button @click="fnStore.openConfig()">配置账号</button>
        </div>
      </div>
      <div v-else class="fn-manager fn-split-manager">
        <div class="fn-manager-head">
          <div class="fn-status-text">
            <span class="fn-status-dot" :class="{ off: !fnStore.fnStatus.configured }"></span>{{ headText() }}
          </div>
          <div class="fn-head-actions">
            <button id="fnRefreshFnBtn" title="刷新歌单与收藏列表" :disabled="fnStore.managerLoading" :aria-busy="fnStore.managerLoading" @click="fnStore.reloadManager()"><span v-if="fnStore.managerLoading" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> 刷新</button>
            <button id="fnCfgBtn" @click="fnStore.openConfig()">配置账号</button>
          </div>
        </div>
        <input type="file" id="fnPlImportFile" ref="plImportFile" accept=".json,application/json" style="display:none" @change="onPlImportChange">
        <input type="file" id="fnFavImportFile" ref="favImportFile" accept=".json,application/json" style="display:none" @change="onFavImportChange">
        <div class="fn-manager-body fn-split-body">
          <!-- 左侧：收藏置顶 + 歌单列表 -->
          <div class="fn-split-left">
            <div class="fn-left-actions">
              <button type="button" id="fnLeftNewPlBtn" class="iconbtn" title="新建歌单" :disabled="fnStore.createPlBusy" @click="openNewPlaylistPrompt()"><i class="iconfont ri-play-list-add-line"></i></button>
              <button type="button" id="fnLeftExportAllBtn" class="iconbtn" title="导出全部歌单备份" :disabled="!!fnStore.exportBusy" :aria-busy="fnStore.exportBusy==='all'" @click="fnStore.exportAllPlaylists()"><span v-if="fnStore.exportBusy==='all'" class="ma-spinner"></span><i v-else class="iconfont ri-download-2-line"></i></button>
              <button type="button" id="fnLeftImportPlBtn" class="iconbtn" title="从备份 JSON 导入歌单" :disabled="fnStore.importBusy" :aria-busy="fnStore.plImportBusy" @click="openFilePicker('pl')"><span v-if="fnStore.plImportBusy" class="ma-spinner"></span><i v-else class="iconfont ri-upload-2-line"></i></button>
            </div>
            <div class="fn-left-search"><input id="fnPlSearch" v-model="fnStore.fnPlQuery" placeholder="搜索歌单名称"></div>
            <div class="fn-error" id="fnPlBackupMsg" v-show="fnStore.plBackupMsg">{{ fnStore.plBackupMsg }}</div>
            <div class="fn-error" id="fnFavBackupMsg" v-show="fnStore.favBackupMsg">{{ fnStore.favBackupMsg }}</div>
            <div class="fn-error" v-if="fnStore.fnStatus.error">{{ fnStore.fnStatus.error }}</div>
            <div class="fn-split-empty" v-if="!fnStore.fnStatus.configured">尚未配置飞牛音乐账号：请点击右上角“配置账号”完成登录。</div>
            <div id="fnSplitList" class="fn-split-list">
              <button type="button" class="fn-split-item" :class="{ active: fnStore.fnSelKind === 'fav' }" title="收藏列表" @click="fnStore.selectItem('fav', '')">
                <i class="iconfont ri-heart-fill fn-split-icon"></i><span class="fn-split-name">收藏</span><span class="fn-split-count">{{ fnStore.fnFavItems.length }}</span>
              </button>
              <button v-for="pl in fnStore.splitList.slice(1)" :key="pl.guid" type="button" class="fn-split-item" :class="{ active: fnStore.fnSelKind === 'pl' && pl.guid === fnStore.fnSelGuid }" :title="pl.name" @click="fnStore.selectItem('pl', pl.guid)">
                <span v-if="fnStore.fnSelKind === 'pl' && pl.guid === fnStore.fnSelGuid && fnStore.fnTracksLoading" class="ma-spinner"></span><i v-else class="iconfont ri-music-2-fill fn-split-icon"></i><span class="fn-split-name">{{ pl.name }}</span><span class="fn-split-count">{{ pl.count }}</span>
              </button>
              <div class="fn-split-empty" v-if="!fnStore.splitList.length || (fnStore.fnStatus.configured && fnStore.fnPlQuery && !fnStore.splitList.slice(1).length)">
                {{ fnStore.fnStatus.configured ? (fnStore.fnPlQuery ? ('没有匹配“' + fnStore.fnPlQuery + '”的歌单') : '还没有歌单，可点击上方“新建歌单”图标') : '暂无歌单列表' }}
              </div>
            </div>
          </div>
          <!-- 右侧：当前选中收藏/歌单的歌曲列表 -->
          <div class="fn-split-right">
            <div class="fn-split-right-headrow">
              <div class="fn-split-right-head" id="fnSplitRightHead">
                <div class="fn-detail-cover">
                  <i v-if="fnStore.fnSelKind === 'fav'" class="iconfont ri-heart-fill"></i>
                  <img v-else-if="plHeaderCoverTrack" :src="rowCoverUrl(plHeaderCoverTrack)" alt="" @error="onRowCoverError(plHeaderCoverTrack)">
                  <i v-else class="iconfont ri-music-2-fill"></i>
                </div>
                <div class="fn-detail-main">
                  <div class="fn-detail-title">{{ fnStore.fnSelKind === 'fav' ? '收藏' : (fnStore.fnPlDetailInfo.name || '歌单') }}</div>
                  <div class="fn-detail-meta" id="fnRightMeta">{{ fnStore.rightMeta }}</div>
                </div>
              </div>
              <div class="fn-split-right-tools" id="fnSplitRightTools">
                <button type="button" id="fnRightPlayAllBtn" :data-fn-playall="fnStore.fnSelKind === 'fav' ? 'fav' : 'pl'" :title="fnStore.fnSelKind === 'fav' ? '将收藏歌曲加入右侧播放列表并播放第一首' : '将歌单歌曲加入右侧播放列表并播放第一首'" :disabled="!!playerStore.openingPath" :aria-busy="!!playerStore.openingPath" @click="fnStore.playAllFromScope(fnStore.fnSelKind === 'fav' ? 'fav' : 'pl')"><span v-if="playerStore.openingPath" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放全部</button>
                <button v-if="fnStore.fnSelKind === 'fav'" type="button" id="fnRightExportBtn" class="iconbtn" title="导出收藏列表备份" :disabled="!!fnStore.exportBusy" :aria-busy="fnStore.exportBusy==='fav'" @click="fnStore.exportFavoritesBackup()"><span v-if="fnStore.exportBusy==='fav'" class="ma-spinner"></span><i v-else class="iconfont ri-download-2-line"></i></button>
                <button v-if="fnStore.fnSelKind === 'fav'" type="button" id="fnRightImportBtn" class="iconbtn" title="从备份 JSON 导入收藏" :disabled="fnStore.importBusy" :aria-busy="fnStore.favImportBusy" @click="openFilePicker('fav')"><span v-if="fnStore.favImportBusy" class="ma-spinner"></span><i v-else class="iconfont ri-upload-2-line"></i></button>
                <button v-if="fnStore.fnSelKind === 'fav'" type="button" id="fnRightClearBtn" class="danger iconbtn" title="清空全部收藏" :disabled="fnStore.clearFavBusy || !fnStore.fnFavItems.length || fnStore.importBusy" :aria-busy="fnStore.clearFavBusy" @click="fnStore.clearFavorites()"><span v-if="fnStore.clearFavBusy" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i></button>
                <button v-else type="button" id="fnRightExportBtn" class="iconbtn" title="导出该歌单" :disabled="!!fnStore.exportBusy" :aria-busy="fnStore.exportBusy==='pl'" @click="fnStore.exportPlaylistBackup(fnStore.fnSelGuid, String(fnStore.fnPlDetailInfo.name || ''))"><span v-if="fnStore.exportBusy==='pl'" class="ma-spinner"></span><i v-else class="iconfont ri-download-2-line"></i></button>
                <button v-if="fnStore.fnSelKind === 'pl'" type="button" id="fnRightDelBtn" class="danger iconbtn" title="删除该歌单" :disabled="fnStore.deletePlBusy" :aria-busy="fnStore.deletePlBusy" @click="onDeletePlaylist()"><span v-if="fnStore.deletePlBusy" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i></button>
              </div>
            </div>
        <div id="fnImportProgress" class="bt-progress-wrap fn-import-progress" v-show="fnStore.importProgVisible">
          <div style="display:flex;align-items:center;gap:8px">
            <div class="bt-progressbar" style="flex:1"><span id="fnImportProgFill" class="bt-progressfill" :style="{ width: fnStore.importProgPct + '%' }"></span></div>
            <span id="fnImportProgPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ fnStore.importProgPct }}%</span>
          </div>
          <div id="fnImportProgInfo" class="muted" style="font-size:12px;margin-top:6px">{{ fnStore.importProgInfo }}</div>
        </div>
            <div class="fn-split-search"><div class="fn-pl-form"><input id="fnRightSearch" :value="fnStore.fnSelKind === 'fav' ? fnStore.fnFavQuery : fnStore.fnPlDetailQuery" placeholder="搜索歌名 / 歌手 / 专辑" @input="onRightSearch($event.target.value)"></div></div>
            <div class="fn-split-right-body" id="fnRightListBody">
              <Loading v-if="fnStore.fnTracksLoading && fnStore.fnSelKind === 'pl'" text="加载歌曲..." />
              <div class="fn-empty" v-else-if="!fnStore.rightTotal">
                {{ (fnStore.fnSelKind === 'fav' ? fnStore.fnFavQuery : fnStore.fnPlDetailQuery)
                  ? ('没有匹配“' + (fnStore.fnSelKind === 'fav' ? fnStore.fnFavQuery : fnStore.fnPlDetailQuery) + '”的' + (fnStore.fnSelKind === 'fav' ? '收藏歌曲' : '歌曲'))
                  : (fnStore.fnSelKind === 'fav' ? '还没有收藏歌曲，可在歌曲卡片上点击 ♡ 收藏到飞牛音乐' : '歌单里还没有歌曲，可在歌曲卡片或编辑页点击“+ 歌单”添加') }}
              </div>
              <div class="fn-song-list" v-else>
                <div class="fn-song-head"><span></span><span></span><span>歌曲</span><span>专辑</span><span>时长</span><span>大小</span><span>格式</span><span></span></div>
                <div v-for="(t, i) in fnStore.rightPageRows" :key="t.guid || i" class="fn-song-row">
                  <span class="fn-song-idx">{{ (i + 1) < 10 ? ('0' + (i + 1)) : String(i + 1) }}</span>
                  <div class="fn-song-cover">
                    <img v-if="rowHasCover(t)" :src="rowCoverUrl(t)" alt="" @error="onRowCoverError(t)">
                    <i v-else class="iconfont ri-music-2-fill"></i>
                  </div>
                  <div class="fn-song-main">
                    <div class="fn-song-title">{{ t.title || '(无标题)' }}</div>
                    <div class="fn-song-meta">{{ t.artist || '' }}</div>
                  </div>
                  <div class="fn-song-album">{{ t.album || '—' }}</div>
                  <span class="fn-song-dur">{{ rowDur(t) }}</span>
                  <span class="fn-song-size">{{ rowSize(t) }}</span>
                  <span class="fn-song-fmt">{{ t.format || '—' }}</span>
                  <div class="fn-song-actions">
                    <button type="button" class="fn-song-play-btn" title="播放" aria-label="播放" :disabled="!fnTrackPlayPath(t) || playerStore.openingPath === fnTrackPlayPath(t)" :aria-busy="playerStore.openingPath === fnTrackPlayPath(t)" @click="onRowPlay(t)"><span v-if="playerStore.openingPath === fnTrackPlayPath(t)" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i></button>
                    <button v-if="fnStore.fnSelKind === 'fav'" type="button" class="fn-song-rm-btn" title="移出收藏" aria-label="移出收藏" :disabled="!!fnStore.fnRowBusy['fav:' + (t.guid || '')]" :aria-busy="!!fnStore.fnRowBusy['fav:' + (t.guid || '')]" @click="onRemoveFavorite(t)"><span v-if="fnStore.fnRowBusy['fav:' + (t.guid || '')]" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i></button>
                    <button v-else type="button" class="fn-song-rm-btn" title="从歌单移出" aria-label="从歌单移出" :disabled="!!fnStore.fnRowBusy['pl:' + (t.guid || '')]" :aria-busy="!!fnStore.fnRowBusy['pl:' + (t.guid || '')]" @click="onRemoveFromPlaylist(t)"><span v-if="fnStore.fnRowBusy['pl:' + (t.guid || '')]" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i></button>
                  </div>
                </div>
                <div class="fn-pager">
                  <button type="button" id="fnFavPrevBtn" v-if="fnStore.fnSelKind === 'fav'" :disabled="fnStore.fnFavPage <= 0 || fnStore.fnTracksLoading" @click="pagerPrev()"><i class="iconfont ri-arrow-left-line"></i> 上一页</button>
                  <button type="button" id="fnPlPrevBtn" v-else :disabled="fnStore.fnPlDetailPage <= 0 || fnStore.fnTracksLoading" @click="pagerPrev()"><i class="iconfont ri-arrow-left-line"></i> 上一页</button>
                  <span class="fn-pager-info">{{ fnStore.rightTotal ? ('第 ' + (fnStore.fnSelKind === 'fav' ? fnStore.fnFavPage : fnStore.fnPlDetailPage) + 1 + ' / ' + fnStore.rightPages + ' 页 · 显示 ' + ((fnStore.fnSelKind === 'fav' ? fnStore.fnFavPage : fnStore.fnPlDetailPage) * fnStore.FN_PAGE_SIZE + 1) + '-' + Math.min(fnStore.rightTotal, ((fnStore.fnSelKind === 'fav' ? fnStore.fnFavPage : fnStore.fnPlDetailPage) + 1) * fnStore.FN_PAGE_SIZE) + '，共 ' + fnStore.rightTotal + ' 首') : '暂无歌曲' }}</span>
                  <button type="button" id="fnFavNextBtn" v-if="fnStore.fnSelKind === 'fav'" :disabled="fnStore.fnFavPage >= fnStore.rightPages - 1 || fnStore.fnTracksLoading" @click="pagerNext()"><i class="iconfont ri-arrow-left-line fn-icon-flip"></i> 下一页</button>
                  <button type="button" id="fnPlNextBtn" v-else :disabled="fnStore.fnPlDetailPage >= fnStore.rightPages - 1 || fnStore.fnTracksLoading" @click="pagerNext()"><i class="iconfont ri-arrow-left-line fn-icon-flip"></i> 下一页</button>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 新建歌单内联弹窗（原 fnOpenNewPlaylistPrompt 独立弹窗→内联） -->
      <div v-if="newPlOpen" class="fn-newpl-overlay">
        <div class="fn-newpl-box">
          <div class="formrow"><span class="muted">歌单名称</span><input type="text" id="fnNewPlNameInput" v-model="newPlName" maxlength="100" placeholder="输入新歌单名称" autofocus></div>
          <div class="modal-actions">
            <button class="primary" id="fnNewPlGoBtn" :disabled="fnStore.createPlBusy" :aria-busy="fnStore.createPlBusy" @click="createNewPlaylist()"><span v-if="fnStore.createPlBusy" class="ma-spinner"></span><i v-else class="iconfont ri-play-list-add-line"></i> {{ fnStore.createPlBusy ? '创建中...' : '创建' }}</button>
            <button @click="newPlOpen = false">取消</button>
          </div>
        </div>
      </div>
    </template>
  </ModalShell>
</template>

<style scoped>
.fn-newpl-overlay { position: fixed; inset: 0; display: flex; align-items: center; justify-content: center; background: var(--overlay, rgba(0,0,0,.45)); z-index: 2000; backdrop-filter: blur(2px); }
.fn-newpl-box { width: min(360px, 90vw); background: var(--modal-bg, #1e1e2e); border: 1px solid var(--border); border-radius: 14px; padding: 18px 20px; box-shadow: 0 12px 32px rgba(0,0,0,.28), inset 0 1px 0 rgba(255,255,255,.05); }
.fn-newpl-box .formrow{margin:8px 0}
.fn-newpl-box .modal-actions{margin-top:14px}
.fn-newpl-box .modal-actions button{min-width:76px;justify-content:center}
</style>