<script setup>
// 整理归档弹窗（照抄 openOrganize web.go:6568-6647 的 DOM/类名/文案）。
// 模板选择（常用组合 + 路径模板 + 示例）→ 预览表格（changes/conflicts）→ 执行整理（appConfirm + 进度条轮询）。
import { computed } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useOrganizeStore, orgPresets, orgExample } from '../stores/organize.js'

const emit = defineEmits(['close'])

const store = useOrganizeStore()

// 示例路径（照抄 orgExample js:6546；Vue 插值自动转义，等价原 esc(ex)）
const examplePath = computed(() => orgExample(store.template))

// 预览汇总文案（照抄 js:6604：总计/不变/待移动/冲突/同名自动命名/仅显示前 N 条）
const previewSummary = computed(() => {
  const j = store.preview
  if (!j) return ''
  const ch = j.changes || []
  const pending = ch.filter((x) => !x.conflict).length
  let s = '总计 ' + j.total + ' 首，不变 ' + j.unchanged + '，待移动 ' + pending + '，冲突 ' + j.conflicts
  if (j.suffixed) s += '，同名自动命名 ' + j.suffixed
  if (j.truncated) s += '（仅显示前 ' + ch.length + ' 条）'
  return s
})

// 预览前 300 条（照抄 limit=Math.min(ch.length,300)）
const previewItems = computed(() => {
  const j = store.preview
  if (!j) return []
  return (j.changes || []).slice(0, 300)
})
const previewRest = computed(() => {
  const j = store.preview
  if (!j) return 0
  const ch = j.changes || []
  return ch.length > Math.min(ch.length, 300) ? ch.length - Math.min(ch.length, 300) : 0
})
</script>

<template>
  <ModalShell :open="store.open" title="整理归档" @close="emit('close')">
    <template #body>
      <div class="formrow"><div class="muted">常用组合</div><select id="orgPreset" :value="String(store.presetIdx)" @change="store.setPreset(Number($event.target.value))"><option v-for="(p, i) in orgPresets" :key="i" :value="String(i)">{{ p.label }}</option></select></div>
      <div class="formrow"><div class="muted">路径模板</div><input type="text" id="org_tpl" :value="store.template" @input="store.setTemplate($event.target.value)"></div>
      <div id="orgExample" class="edit-path" style="line-height:1.8">示例歌曲：<b>周杰伦</b>《简单爱》（专辑《范特西》，2001年，第3首，flac）<br>整理后路径：<span class="ok">{{ examplePath }}</span></div>
      <div class="muted" style="font-size:12px;line-height:1.8;margin:8px 0">
        <b>模板变量说明：</b><br>
        {artist}=歌手 · {album}=专辑 · {title}=歌名 · {year}=年份 · {track}=曲目号（自动补零，如 03） · {disc}=碟号 · {ext}=扩展名（如 flac） · {format}=格式 · {filename}=原文件名<br>
        斜杠 <b>/</b> 表示创建文件夹层级。留空路径段会自动跳过；未知歌手/专辑会使用“未知歌手/未知专辑”。<br>
        执行前建议先点“预览整理”，目标文件已存在时会自动跳过；移动后可在“操作历史”中撤销。
      </div>
      <div style="margin:10px 0">
        <button id="orgPreviewBtn" :disabled="store.previewLoading || store.applyRunning" :aria-busy="store.previewLoading" @click="store.previewPlan()"><span v-if="store.previewLoading" class="ma-spinner"></span> {{ store.previewLoading ? '预览中...' : '预览整理' }}</button>
        <button class="primary" id="orgApplyBtn" :disabled="store.applyRunning || store.previewLoading" :aria-busy="store.applyRunning" @click="store.applyPlan()"><span v-if="store.applyRunning" class="ma-spinner"></span> {{ store.applyRunning ? '整理中...' : '执行整理' }}</button>
      </div>

      <div id="orgResult" class="items">
        <!-- 应用进行中：照抄 orgApplyBtn 的进度条 DOM -->
        <div v-if="store.applyRunning" class="bt-progress-wrap">
          <div style="display:flex;align-items:center;gap:8px">
            <div class="bt-progressbar" style="flex:1"><span id="orgProgressFill" class="bt-progressfill" :style="{ width: store.applyPct + '%' }"></span></div>
            <span id="orgProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.applyPct }}%</span>
          </div>
          <div id="orgProgressInfo" class="muted" style="font-size:12px;margin-top:6px">{{ store.applyInfo }}</div>
        </div>

        <!-- 应用完成/失败 -->
        <template v-else-if="store.applyResult || store.applyFailed">
          <div v-if="store.applyResult" class="ok">{{ store.applyResult }}</div>
          <div v-for="(er, i) in store.applyErrors" :key="i" class="item warn">{{ er.path }} → {{ er.error }}</div>
          <div v-if="store.applyFailed" class="warn">{{ store.applyFailed }}</div>
        </template>

        <!-- 预览中 -->
        <Loading v-else-if="store.previewLoading" text="计算中..."></Loading>

        <!-- 预览失败 -->
        <div v-else-if="store.previewError" class="warn">预览失败: {{ store.previewError }}</div>

        <!-- 预览结果 -->
        <template v-else-if="store.preview">
          <div class="muted">{{ previewSummary }}</div>
          <div v-for="(c, i) in previewItems" :key="i" class="item">
            <template v-if="c.conflict"><span class="warn">[冲突] {{ c.reason || '' }}</span><br></template>
            <template v-else-if="c.autosuffix"><span class="muted">[同名自动命名]</span><br></template>
            {{ c.from }}<br><span class="ok">→ {{ c.to }}</span>
          </div>
          <div v-if="previewRest" class="muted">...还有 {{ previewRest }} 条</div>
          <div v-if="!(store.preview.changes || []).length" class="muted">无需移动</div>
        </template>

        <!-- 尚未预览 / 模板已变化提示 -->
        <div v-else class="muted">{{ store.previewHint || '尚未预览' }}</div>
      </div>
    </template>
  </ModalShell>
</template>