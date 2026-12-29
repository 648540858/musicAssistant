<script setup>
// 批量打标（增量刮削）弹窗。照抄 web.go:6261-6280 openBatchTagModal 的 DOM/类名/文案：
// .muted 说明 → .fields#btFields 8 个 .bt-field 勾选 → .formrow 处理范围#btScope →
// #btFilterInfo → .formrow 处理数量#btLimit → .fields mt6 #btOverwrite/#btSkipComplete →
// .muted 说明 → #btCheckInfo(muted|warn) → .modal-actions #btStartBtn/#btStopBtn.hidden →
// #btProgressWrap.bt-progress-wrap.hidden → #btResult.items。
// 字段/范围/覆盖/跳过变化 → updateBatchTagCheck（refreshCheck）；打开 → checkExistingJob（store.openModal）。
import { computed } from 'vue'
import ModalShell from './ModalShell.vue'
import { useBatchTagStore, btFieldDefs } from '../stores/batchTag.js'
import { useSongsStore } from '../stores/songs.js'

const emit = defineEmits(['close'])

const store = useBatchTagStore()
const songsStore = useSongsStore()

// #btFilterInfo 文案（renderBatchTagFilterInfo 照抄 js:6337，响应式：依赖 songsStore 筛选态与 scope）
const filterInfo = computed(() => store.renderBatchTagFilterInfo())

function toggleField(f, checked) {
  const set = new Set(store.selectedFields)
  if (checked) set.add(f)
  else set.delete(f)
  store.selectedFields = [...set]
  store.refreshCheck()
}
function onScopeChange() {
  store.refreshCheck()
}

const resultCls = computed(() => (store.resultOk ? 'ok' : 'warn'))
</script>

<template>
  <ModalShell :open="store.open" title="刮削元数据" @close="emit('close')">
    <template #body>
      <div class="muted" style="font-size:12px;margin-bottom:8px">选择需要补充的标签，仅补充所选标签中缺失的字段，不会覆盖已有内容。</div>

      <div class="fields" id="btFields">
        <label v-for="d in btFieldDefs" :key="d[0]">
          <input type="checkbox" class="bt-field" :value="d[0]" :checked="store.selectedFields.includes(d[0])" @change="toggleField(d[0], $event.target.checked)">
          {{ d[1] }}
        </label>
      </div>

      <div class="formrow">
        <div class="muted">处理范围</div>
        <select id="btScope" :value="store.scope" @change="onScopeChange()">
          <option value="filtered">当前列表筛选结果</option>
          <option value="all">全部曲库</option>
          <option value="unknown">仅未知歌手</option>
        </select>
      </div>
      <div class="muted" id="btFilterInfo" style="font-size:11px;line-height:1.5;margin:-2px 0 8px 0">{{ filterInfo }}</div>

      <div class="formrow">
        <div class="muted">处理数量</div>
        <select id="btLimit" :value="store.limit" @change="store.limit = Number($event.target.value)">
          <option :value="0">全部</option>
          <option :value="20">20 首</option>
          <option :value="50">50 首</option>
          <option :value="100">100 首</option>
        </select>
      </div>

      <div class="fields" style="margin-top:6px">
        <label><input type="checkbox" id="btOverwrite" v-model="store.overwrite" @change="store.refreshCheck()"> 覆盖已有标签</label>
        <label><input type="checkbox" id="btSkipComplete" v-model="store.skipComplete" @change="store.refreshCheck()"> 跳过标签完整的歌曲</label>
      </div>
      <div class="muted" style="font-size:11px;line-height:1.6;margin-top:4px">勾选“覆盖已有标签”时，刮削到的所选标签会覆盖已有值；取消则只补缺失字段。“跳过标签完整的歌曲”只处理所选标签中有缺失的歌曲。</div>

      <div id="btCheckInfo" :class="store.checkInfoCls" style="font-size:12px;margin-top:8px">{{ store.checkInfoText }}</div>

      <div class="modal-actions">
        <button class="primary" id="btStartBtn" :disabled="store.startDisabled" :aria-busy="store.starting" @click="store.start()"><span v-if="store.starting" class="ma-spinner"></span> {{ store.starting ? '启动中...' : '开始增量补充' }}</button>
        <button class="danger" id="btStopBtn" :class="{ hidden: store.stopBtnHidden }" :disabled="store.stopping" :aria-busy="store.stopping" @click="store.stop()"><span v-if="store.stopping" class="ma-spinner"></span> {{ store.stopping ? '正在停止...' : '停止' }}</button>
      </div>

      <div id="btProgressWrap" class="bt-progress-wrap" :class="{ hidden: !store.progressVisible }">
        <div style="display:flex;align-items:center;gap:8px">
          <div class="bt-progressbar" style="flex:1"><span id="btProgressFill" class="bt-progressfill" :style="{ width: store.progressPct + '%' }"></span></div>
          <span id="btProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.progressPct }}%</span>
        </div>
        <div id="btProgress" class="muted" style="font-size:12px;margin-top:6px">{{ store.progressText }}</div>
      </div>

      <div v-if="store.repairVisible" id="btRepairWrap" class="bt-repair-wrap" style="margin-top:10px">
        <div id="btRepairInfo" :class="store.repairResultVisible && !store.repairRunning ? (store.repairResultOk ? 'ok' : 'warn') : 'warn'" style="font-size:12px;line-height:1.6">{{ store.repairInfoText }}</div>
        <div class="modal-actions" style="margin-top:8px" v-if="store.needRepair > 0 || store.repairRunning">
          <button class="primary" id="btRepairBtn" :disabled="store.repairDisabled" :aria-busy="store.repairRunning" @click="store.repairAll()"><span v-if="store.repairRunning" class="ma-spinner"></span> {{ store.repairBtnText }}</button>
        </div>
      </div>

      <div id="btResult" class="items" style="margin-top:10px;min-height:0" :class="{ hidden: !store.resultVisible }">
        <div v-if="store.resultVisible" :class="resultCls">{{ store.resultText }}</div>
      </div>
    </template>
  </ModalShell>
</template>