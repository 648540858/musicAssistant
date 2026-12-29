<script setup>
// 操作历史弹窗（原 web.go openHistory/renderHistory js:7487-7630 移植）。
// DOM 结构/类名/文案照抄 #historyModal：hist-toolbar（搜索/刷新/加载更多/清空）+
// hist-tabs 筛选 + hist-summary 统计卡 + bt-progress-wrap 撤销进度条 + hist-list 操作卡片。
// 筛选/搜索直接写 store.filter/store.query（historyMatches 计算 shown）；撤销走 store.undoOp
// （确认框 checkbox「遇见错误时继续撤销其余项目」→ continue_error=1）。
import { computed } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useHistoryStore, histTypeInfo, deleteOpUndoable, historyMatches } from '../stores/history.js'

const store = useHistoryStore()

// btFieldLabel（js:6294）：字段 → 中文标签（hist-chip 用）。编辑/刮削域未移植，本地照抄 btFieldDefs。
const BT_FIELD_LABELS = { title: '歌名', artist: '歌手', album: '专辑', year: '年份', track: '曲目号', disc: '碟号', lyrics: '歌词', cover: '封面' }
function btFieldLabel(f) { return BT_FIELD_LABELS[f] || f }

// renderHistory 的筛选 tab（js:7562）：全部/可撤销/已撤销/删除记录 + 计数
const filterTabs = computed(() => [
  ['all', '全部', store.stats.all],
  ['undoable', '可撤销', store.stats.undoable],
  ['undone', '已撤销', store.stats.undone],
  ['delete', '删除记录', store.stats.deletes],
])

const shownOps = computed(() => store.shown)

// 操作时间：照抄原 new Date((o.time||0)*1000).toLocaleString()
function opTime(o) { return new Date((o.time || 0) * 1000).toLocaleString() }

// changed_fields 安全数组（照抄 Array.isArray 守卫）
function changedFields(o) {
  const d = (o && o.details) || {}
  const c = d.changed_fields
  return Array.isArray(c) ? c : []
}
function moveList(o) {
  const d = (o && o.details) || {}
  return Array.isArray(d.moves) ? d.moves : []
}
function deletePaths(o) {
  const d = (o && o.details) || {}
  return Array.isArray(d.paths) ? d.paths : []
}

// 状态/按钮判定（照抄 stateHtml/actionHtml）：已撤销 → 状态徽标；
// 永久删除 → permanent 徽标；其余 → 撤销按钮。
// 新版彻底删除记录带 details.permanent 标记；旧版永久删除记录无任何标记，
// 同样不可恢复，但文案区分。
function isUndone(o) { return !!o.undone }
function isPermDelete(o) { return o.type === 'delete' && !!(o.details && o.details.permanent) }
function isPermanent(o) { return o.type === 'delete' && !deleteOpUndoable(o) }
function canUndo(o) { return !isUndone(o) && !isPermanent(o) }
function opTypeInfo(o) {
  const info = histTypeInfo(o.type)
  return o.type === 'delete' && isPermDelete(o) ? { ...info, label: '彻底删除' } : info
}
</script>

<template>
  <ModalShell :open="store.open" title="操作历史" overlay-class="modal history-modal" @close="store.closeModal()">
    <template #body>
      <div class="hist-toolbar">
        <div class="hist-search-wrap">
          <input class="hist-search" placeholder="搜索路径、操作类型、来源..." :value="store.query" @input="store.query = $event.target.value" @keydown.esc="store.query = ''">
          <button v-if="store.query" class="search-clear-btn hist-search-clear" type="button" title="清空搜索" aria-label="清空搜索" @click="store.query = ''"><i class="iconfont ri-close-line"></i></button>
        </div>
        <button :disabled="store.loading" :aria-busy="store.loading" @click="store.loadHistory(true)"><span v-if="store.loading" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> 刷新</button>
        <button v-show="store.hasMore" :disabled="store.loading" :aria-busy="store.loading" @click="store.loadHistory(false)"><span v-if="store.loading" class="ma-spinner"></span><i v-else class="iconfont ri-arrow-down-line"></i> 加载更多</button>
        <button title="清空全部操作记录（回收站文件不受影响）" :disabled="store.clearing" :aria-busy="store.clearing" @click="store.historyClear()"><span v-if="store.clearing" class="ma-spinner"></span><i v-else class="iconfont ri-delete-bin-line"></i> {{ store.clearing ? '清空中...' : '清空历史' }}</button>
      </div>
      <div class="hist-tabs">
        <button
          v-for="t in filterTabs"
          :key="t[0]"
          class="hist-tab"
          :class="{ active: store.filter === t[0] }"
          @click="store.filter = t[0]"
        >{{ t[1] }} {{ t[2] }}</button>
      </div>
      <div class="hist-summary">
        <div class="hist-summary-card"><div class="n">{{ store.ops.length }}</div><div class="l">最近操作</div></div>
        <div class="hist-summary-card"><div class="n" style="color:var(--ok)">{{ store.stats.undoable }}</div><div class="l">可撤销</div></div>
        <div class="hist-summary-card"><div class="n">{{ store.stats.undone }}</div><div class="l">已撤销</div></div>
        <div class="hist-summary-card"><div class="n" style="color:var(--warn)">{{ store.stats.deletes }}</div><div class="l">已移入回收站</div></div>
        <div v-if="store.total > store.ops.length" class="muted" style="font-size:12px">共 {{ store.total }} 条，已加载 {{ store.ops.length }} 条</div>
      </div>
      <div v-show="store.undoProgress.visible" class="bt-progress-wrap">
        <div style="display:flex;align-items:center;gap:8px">
          <div class="bt-progressbar" style="flex:1"><span class="bt-progressfill" :style="{ width: store.undoProgress.pct + '%' }"></span></div>
          <span style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.undoProgress.pct }}%</span>
        </div>
        <div class="muted" style="font-size:12px;margin-top:6px">{{ store.undoProgress.info }}</div>
      </div>
      <div class="hist-list">
        <Loading v-if="store.loading && !store.ops.length" text="加载中..." />
        <div v-else-if="store.loadError" class="hist-empty"><i class="iconfont ri-history-line"></i>加载失败: {{ store.loadError }}</div>
        <div v-else-if="!shownOps.length" class="hist-empty"><i class="iconfont ri-history-line"></i>{{ store.ops.length ? '没有匹配的操作记录' : '暂无操作记录' }}</div>
        <div
          v-else
          v-for="o in shownOps"
          :key="o.id"
          class="hist-card"
          :class="['kind-' + histTypeInfo(o.type).cls, { undone: isUndone(o) }]"
        >
          <div class="hist-card-top">
            <span class="hist-type"><i class="iconfont" :class="opTypeInfo(o).icon"></i>{{ opTypeInfo(o).label }}</span>
            <span class="hist-id">#{{ o.id }}</span>
            <span class="hist-time">{{ opTime(o) }}</span>
            <span v-if="isUndone(o)" class="hist-state undone">已撤销</span>
            <span v-else-if="isPermanent(o)" class="hist-state permanent">{{ isPermDelete(o) ? '彻底删除（不可恢复）' : '永久删除（旧记录，不可恢复）' }}</span>
            <span class="hist-source">来源: {{ o.source || '-' }}</span>
            <button v-if="canUndo(o)" class="hist-undo-btn" :disabled="store.undoingId !== null" :aria-busy="store.undoingId === o.id" @click="store.undoOp(o.id)"><span v-if="store.undoingId === o.id" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> {{ store.undoingId === o.id ? '撤销中...' : '撤销' }}</button>
          </div>
          <div class="hist-path">{{ o.path || '-' }}<span v-if="o.new_path" class="arrow">→</span>{{ o.new_path || '' }}</div>
          <div v-if="changedFields(o).length" class="hist-chips">
            <span v-for="f in changedFields(o)" :key="f" class="hist-chip">{{ btFieldLabel(f) }}</span>
          </div>
          <details v-if="o.type === 'organize' && moveList(o).length" class="hist-details">
            <summary>查看移动明细（{{ moveList(o).length }} 个文件）</summary>
            <div v-for="(mv, i) in moveList(o).slice(0, 50)" :key="i" class="hist-move-line">{{ mv.from || '' }} → {{ mv.to || '' }}</div>
            <div v-if="moveList(o).length > 50" class="hist-move-line">...还有 {{ moveList(o).length - 50 }} 个</div>
          </details>
          <details v-if="o.type === 'delete' && deletePaths(o).length > 1" class="hist-details">
            <summary>查看{{ isPermDelete(o) ? '彻底删除' : '移入回收站' }}明细（{{ deletePaths(o).length }} 个文件）</summary>
            <div v-for="(dp, i) in deletePaths(o).slice(0, 50)" :key="i" class="hist-move-line">{{ dp }}</div>
            <div v-if="deletePaths(o).length > 50" class="hist-move-line">...还有 {{ deletePaths(o).length - 50 }} 个</div>
          </details>
        </div>
      </div>
    </template>
  </ModalShell>
</template>