<script setup>
// 低质音频清理弹窗：独立全库扫描页，仅标记/筛选，删除需确认并经回收站可撤销。
import { computed } from 'vue'
import ModalShell from './ModalShell.vue'
import { useLowQualityStore } from '../stores/lowQuality.js'
import { useSettingsStore } from '../stores/settings.js'
import { fmtBytes, fmtAudioTime } from '../utils/format.js'

const emit = defineEmits(['close', 'play'])
const store = useLowQualityStore()
const settingsStore = useSettingsStore()

const scannedText = computed(() => {
 if (!store.scannedAt) return ''
 const d = new Date(store.scannedAt * 1000)
 const pad = (n) => String(n).padStart(2, '0')
 return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds())
})

function formatMeta(it) {
 const parts = []
 const fmt = String(it.format || '').toUpperCase()
 if (fmt) parts.push(fmt)
 if (it.bitrate_kbps) parts.push(it.bitrate_kbps + 'kbps')
 if (it.sample_rate) {
 parts.push(it.sample_rate >= 1000 ? (Number(it.sample_rate) / 1000).toFixed(it.sample_rate % 1000 ? 1 : 0) + 'kHz' : it.sample_rate + 'Hz')
 }
 if (it.bit_depth) parts.push(it.bit_depth + 'bit')
 if (it.size) parts.push(fmtBytes(it.size))
 if (it.duration) parts.push(fmtAudioTime(Number(it.duration) || 0))
 return parts.join(' · ')
}

function openSettings() {
 emit('close')
 settingsStore.open()
}
</script>

<template>
 <ModalShell :open="store.modalOpen" title="低质清理" box-class="modal-wide" @close="store.close(); emit('close')">
 <template #body>
 <div id="lqResult" class="items">
 <div v-if="store.deleteBarVisible" class="bt-progress-wrap" style="margin:0 0 10px">
 <div style="display:flex;align-items:center;gap:8px">
 <div class="bt-progressbar" style="flex:1"><span class="bt-progressfill" :style="{ width: store.deletePct + '%' }"></span></div>
 <span style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.deletePct }}%</span>
 </div>
 <div class="muted" style="font-size:12px;margin-top:6px">{{ store.deleteInfo }}</div>
 </div>

 <div v-if="store.scanError" class="warn" style="margin-bottom:10px">扫描失败: {{ store.scanError }}</div>

 <div v-if="store.scanning" class="muted" style="padding:24px 0;text-align:center">正在扫描全库并识别低质音频…</div>

 <template v-else-if="store.noFilters">
 <div class="warn" style="display:flex;align-items:center;gap:12px;justify-content:space-between;border:1px solid var(--border2);border-radius:10px;padding:10px">
 <span>当前未启用任何低质音频识别选项（DJ、串烧等分类需在设置中勾选）。</span>
 <button type="button" @click="openSettings">打开设置</button>
 </div>
 </template>

 <template v-else>
 <div class="dup-stats-grid lq-stats-grid">
 <div class="dup-stat"><div class="dup-stat-num">{{ (store.summary && store.summary.total_songs) || 0 }}</div><div class="dup-stat-cap">检出歌曲</div></div>
 <div class="dup-stat"><div class="dup-stat-num">{{ fmtBytes((store.summary && store.summary.total_bytes) || 0) }}</div><div class="dup-stat-cap">涉及文件大小</div></div>
 <div class="dup-stat"><div class="dup-stat-num">{{ store.filterCounts.length }}</div><div class="dup-stat-cap">启用分类</div></div>
 <div class="dup-stat"><div class="dup-stat-num" style="font-size:14px">{{ scannedText || '-' }}</div><div class="dup-stat-cap">扫描时间</div></div>
 </div>

 <div class="lq-hint muted" style="font-size:12px;margin:6px 0 10px">
 仅标记与筛选，不会自动删除；确认移入回收站后可在「操作历史」中撤销恢复。
 </div>

 <div class="lq-filter-bar" style="display:flex;flex-wrap:wrap;gap:8px;margin-bottom:10px">
 <button type="button" :class="{ active: !store.reason }" @click="store.setReason('')">
 全部 {{ (store.summary && store.summary.total_songs) || 0 }}
 </button>
 <button v-for="f in store.filterCounts" :key="f.code" type="button" 
 :class="{ active: store.reason === f.code }" @click="store.setReason(f.code)">
 {{ f.label }} {{ f.count }}
 </button>
 </div>

 <div class="lq-actions" style="display:flex;flex-wrap:wrap;align-items:center;gap:10px;margin-bottom:10px">
 <label style="display:flex;align-items:center;gap:6px;font-size:13px">
 <input type="checkbox" :checked="store.allPageSelected" @change="store.togglePageAll()"> 全选当前页
 </label>
 <button type="button" :disabled="store.detailLoading" @click="store.startScan()">重新扫描</button>
 <button type="button" :disabled="!store.selectedCount" @click="store.clearSelection()">清空选择</button>
 <span class="muted" style="font-size:12px">已选 {{ store.selectedCount }} / 筛选结果 {{ store.total }} / 共 {{ (store.summary && store.summary.total_songs) || 0 }} 首</span>
 <button type="button" class="danger" :disabled="!store.selectedCount || store.deleteBusy" @click="store.deleteSelected()">
 {{ store.deleteBusy ? '正在移入...' : '移入回收站 (' + store.selectedCount + ')' }}
 </button>
 </div>

 <div v-if="store.detailLoading" class="muted" style="padding:16px 0;text-align:center">正在加载…</div>
 <div v-else-if="!store.items.length" class="muted" style="padding:24px 0;text-align:center">
 {{ store.reason ? '该分类下没有歌曲' : '没有检测到低质音频' }}
 </div>
 <div v-else class="lq-list">
 <div v-for="it in store.items" :key="it.path" class="lq-row dup-track-card" style="margin-bottom:8px">
 <div style="display:flex;align-items:flex-start;gap:10px">
 <input type="checkbox" style="margin-top:3px" :checked="store.isSelected(it.path)" @change="store.toggleSelect(it.path)">
 <div style="flex:1;min-width:0">
 <div style="display:flex;flex-wrap:wrap;align-items:center;gap:8px">
 <span style="font-weight:600">{{ it.title || '(未知标题)' }}</span>
 <span class="muted" v-if="it.artist">— {{ it.artist }}</span>
 <span class="muted" v-if="it.album">/ {{ it.album }}</span>
 <span v-if="it.version_label" class="dup-diff-badge">{{ it.version_label }}</span>
 </div>
 <div class="muted" style="font-size:12px;margin-top:3px;word-break:break-all">{{ it.path }}</div>
 <div class="muted" style="font-size:12px;margin-top:3px">{{ formatMeta(it) }}</div>
 <div style="display:flex;flex-wrap:wrap;gap:6px;margin-top:6px">
 <span v-for="r in it.reasons" :key="r.code" class="lq-reason-badge" :title="r.detail">
 {{ r.label }}<template v-if="r.detail">：{{ r.detail }}</template>
 </span>
 </div>
 </div>
 <div style="display:flex;flex-direction:column;gap:6px;flex-shrink:0">
 <button type="button" @click="emit('play', it.path)">播放</button>
 <button type="button" class="danger" :disabled="store.busyPath === it.path" @click="store.deleteOne(it.path)">
 {{ store.busyPath === it.path ? '正在移入...' : '移入回收站' }}
 </button>
 </div>
 </div>
 </div>
 </div>

 <div class="lq-pager" style="display:flex;align-items:center;justify-content:center;gap:10px;margin-top:12px">
 <button type="button" :disabled="store.page <= 1 || store.detailLoading" @click="store.goPage(store.page - 1)">上一页</button>
 <span class="muted" style="font-size:12px">第 {{ store.page }} / {{ store.totalPages }} 页（每页 {{ store.pageSize }} 条）</span>
 <button type="button" :disabled="store.page >= store.totalPages || store.detailLoading" @click="store.goPage(store.page + 1)">下一页</button>
 </div>
 </template>
 </div>
 </template>
 </ModalShell>
</template>

<style scoped>
.lq-filter-bar button.active { background: var(--accent, #4f8cff); color: #fff; border-color: transparent; }
.lq-reason-badge {
 display: inline-block; padding: 1px 7px; border-radius: 10px; font-size: 11px; line-height: 18px;
 background: rgba(255, 166, 0, 0.16); color: #ffb84d; border: 1px solid rgba(255, 166, 0, 0.35);
}
</style>
