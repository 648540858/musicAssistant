<script setup>
// 刮削弹窗（原 web.go openScrapeResults/renderScrapeModalScaffold/renderScrapeModalCandidates/
// renderCandEditor js:4535-4888 移植；绑定 stores/scrape.js）。
// 单首刮削弹窗为编辑上下文与播放器上下文共用状态机（照抄 scrapeModalContext/Path/...
// js:4524-4534）；候选二次编辑器为第二个 ModalShell（原 #candEditorModal，照抄语义：
// 确认后关闭刮削弹窗并应用字段）。DOM 结构/类名/文案照抄：edit-path 完整路径 +
// scrape-field-grid 字段（input-clear-btn 清空）+ fields 歌词/封面过滤（仅 player 上下文）+
// modal-actions 刮削/停止/fieldHint + scrape-results 候选卡片 + cand-edit-* 编辑器。
import { reactive } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useScrapeStore, SCRAPE_FIELD_DEFS, CAND_EDITOR_FIELDS, coverPreviewUrl } from '../stores/scrape.js'

const scrapeStore = useScrapeStore()

// 候选封面图加载失败回退（原 img.onerror → thumb.innerHTML 图标，js:4873）
const thumbFailed = reactive({})
function candKey(c) { return (c.provider || '') + '|' + (c.id || '') + '|' + (c.title || '') }

// 清空字段并聚焦（原 bindInputClearButtons js:4756-4768）
function clearField(key) {
  scrapeStore.values[key] = ''
  const el = document.getElementById('scField_' + key)
  if (el) el.focus()
}

// 歌词/封面过滤互斥（原 onchange js:4788-4799；候选过滤由计算属性自动承担）
function onLyricsOnlyChange() {
  if (scrapeStore.lyricsOnly) scrapeStore.coverOnly = false
}
function onCoverOnlyChange() {
  if (scrapeStore.coverOnly) scrapeStore.lyricsOnly = false
}

// 候选编辑器字段值文案（照抄 renderCandEditor：有值显示值，无值显示「（无）」）
function editorFieldText(key) {
  const c = scrapeStore.candEditorCandidate
  if (!c) return ''
  const v = key === 'cover' ? c.cover_url : (key === 'lyrics' ? c.lyrics : c[key])
  const s = String(v == null ? '' : v)
  return s.trim() !== '' ? s : '（无）'
}
</script>

<template>
  <!-- 刮削弹窗（照抄 #scrapeModal.scrape-modal > .scrape-box） -->
  <ModalShell :open="scrapeStore.open" :title="scrapeStore.title" overlay-class="scrape-modal" box-base-class="scrape-box" @close="scrapeStore.closeScrapeModal()">
    <template #body>
      <div class="edit-path" :title="scrapeStore.path"><b>完整路径</b>{{ scrapeStore.path }}</div>
      <div v-if="scrapeStore.mode === 'fingerprint'" class="muted" style="font-size:12px;margin-bottom:8px">
        将根据音频指纹匹配：先匹配库内已缓存指纹，未命中且已在设置中配置 AcoustID Key 时再在线识别。
      </div>
      <div v-else class="muted" style="font-size:12px;margin-bottom:8px">修改用于刮削搜索的字段，然后点击下方按钮开始搜索。</div>
      <div class="scrape-field-grid">
        <label class="scrape-field" v-for="[key, label] in SCRAPE_FIELD_DEFS" :key="key">
          {{ label }}
          <span class="input-clear-wrap">
            <input type="text" :id="'scField_' + key" v-model="scrapeStore.values[key]">
            <button type="button" class="input-clear-btn" :class="{ visible: String(scrapeStore.values[key] || '').length > 0 }" :data-clear-for="'scField_' + key" :title="'清空' + label" :aria-label="'清空' + label" @click="clearField(key)"><i class="iconfont ri-close-line"></i></button>
          </span>
        </label>
      </div>
      <div v-if="scrapeStore.context === 'player' && scrapeStore.mode !== 'fingerprint'" class="fields" style="margin-top:4px">
        <label><input type="checkbox" id="scrapeLyricsOnly" v-model="scrapeStore.lyricsOnly" @change="onLyricsOnlyChange"> 仅刮削歌词（只显示包含歌词的候选）</label>
        <label><input type="checkbox" id="scrapeCoverOnly" v-model="scrapeStore.coverOnly" @change="onCoverOnlyChange"> 仅刮削封面（只显示包含封面的候选）</label>
      </div>
      <div class="modal-actions" style="margin-top:8px;margin-bottom:10px">
        <!-- 普通刮削与指纹刮削始终同时展示；任一刮削运行时，该按钮显示 loading，另一个禁用；不再出现「重新刮削」 -->
        <button class="primary" id="scrapeRunBtn" type="button" :disabled="scrapeStore.runBusy || scrapeStore.jobRunning" title="按上方字段搜索元数据" @click="scrapeStore.fetchScrapeCandidates()">
          <template v-if="scrapeStore.mode === 'text' && scrapeStore.runBusy"><span class="ma-spinner"></span> 刮削中...</template>
          <template v-else><i class="iconfont ri-search-line"></i> 普通刮削</template>
        </button>
        <button type="button" id="fingerprintScrapeBtn" :disabled="scrapeStore.runBusy || scrapeStore.jobRunning" title="根据音频指纹匹配库内歌曲或 AcoustID 在线识别" @click="scrapeStore.openFingerprintScrape(scrapeStore.path, scrapeStore.context)">
          <template v-if="scrapeStore.mode === 'fingerprint' && scrapeStore.runBusy"><span class="ma-spinner"></span> 刮削中...</template>
          <template v-else><i class="iconfont ri-fingerprint-line"></i> 指纹刮削</template>
        </button>
        <button type="button" class="danger" id="scrapeStopBtn" v-show="!scrapeStore.stopHidden" @click="scrapeStore.stopScrapeCandidates()"><i class="iconfont ri-close-line"></i> 停止</button>
        <span id="scrapeFieldHint" class="muted" style="font-size:12px">{{ scrapeStore.fieldHint }}</span>
      </div>
      <div id="scrapeModalList" class="scrape-results" v-show="!scrapeStore.listHidden">
        <div v-if="scrapeStore.listError" class="warn">{{ scrapeStore.listError }}</div>
        <Loading v-else-if="scrapeStore.jobRunning && scrapeStore.listStarted && !scrapeStore.candidates.length" :text="scrapeStore.loadingText" />
        <div v-else-if="scrapeStore.listStarted && !scrapeStore.candidates.length" class="hist-empty"><i class="iconfont ri-music-2-fill"></i>{{ scrapeStore.placeholderMsg }}</div>
        <div v-else-if="!scrapeStore.candidates.length && (scrapeStore.placeholderText || scrapeStore.mode === 'fingerprint')" class="muted" id="scrapeListPlaceholder" style="font-size:12px">{{ scrapeStore.mode === 'fingerprint' ? scrapeStore.placeholderMsg : scrapeStore.placeholderText }}</div>
        <template v-else-if="scrapeStore.candidates.length">
          <div class="muted" style="font-size:12px;margin-bottom:6px;grid-column:1/-1">{{ scrapeStore.infoText }}</div>
          <div class="cand-card" v-for="(c, idx) in scrapeStore.candidates" :key="candKey(c)" @click="scrapeStore.selectScrapeCandidate(idx)">
            <div class="thumb">
              <img v-if="c.cover_url && !thumbFailed[candKey(c)]" loading="lazy" :src="coverPreviewUrl(c)" alt="cover" @error="thumbFailed[candKey(c)] = true">
              <i v-else class="iconfont ri-music-2-fill"></i>
            </div>
            <div class="ct">{{ c.title || '(无标题)' }}</div>
            <div class="ca">{{ (c.artist || '未知歌手') + (c.album ? (' · ' + c.album) : '') }}</div>
            <div class="cl" :class="c.lyrics ? 'yes' : 'no'">{{ (c.lyrics ? '有歌词' : '无歌词') + ' · ' + (c.provider_label || c.provider || '') }}</div>
            <button type="button" class="cand-edit-btn" title="编辑候选元数据" aria-label="编辑候选元数据" @click.stop="scrapeStore.openCandEditor(idx)"><i class="iconfont ri-edit-line"></i></button>
          </div>
        </template>
      </div>
    </template>
  </ModalShell>

  <!-- 候选二次编辑器（照抄 #candEditorModal.modal.cand-editor-modal > .modal-box.cand-editor-box） -->
  <ModalShell :open="scrapeStore.candEditorOpen" title="编辑候选元数据" overlay-class="modal cand-editor-modal" box-base-class="modal-box" box-class="cand-editor-box" @close="scrapeStore.closeCandEditor()">
    <template #body>
      <div class="cand-edit-head-info">{{ scrapeStore.candEditorHeadInfo }}</div>
      <div class="cand-edit-toolbar">
        <label style="display:inline-flex;align-items:center;gap:5px;cursor:pointer"><input type="checkbox" id="candPickAll" v-model="scrapeStore.candPickAll" @change="scrapeStore.onPickAllChange()"> 全选可用字段</label>
        <span class="muted" style="font-size:11px">勾选需要覆盖到表单的字段，未勾选的字段保持表单原值</span>
      </div>
      <div class="cand-edit-list">
        <label class="cand-edit-field" v-for="[key, label] in CAND_EDITOR_FIELDS" :key="key" :class="{ disabled: !scrapeStore.candHas(key) }">
          <input type="checkbox" class="cand-pick-cb" v-model="scrapeStore.candPicks[key]" :disabled="!scrapeStore.candHas(key)" @change="scrapeStore.onPickChange()">
          <span class="cand-edit-k">{{ label }}</span>
          <span class="cand-edit-v">
            <template v-if="key === 'cover' && scrapeStore.candHas(key)">
              <div class="cand-edit-cover"><img :src="coverPreviewUrl(scrapeStore.candEditorCandidate)" alt="cover"><div class="cand-edit-cover-url">{{ scrapeStore.candEditorCandidate.cover_url }}</div></div>
            </template>
            <template v-else-if="key === 'lyrics' && scrapeStore.candHas(key)">
              <pre class="cand-edit-lyrics">{{ String(scrapeStore.candEditorCandidate.lyrics || '') }}</pre>
            </template>
            <template v-else>{{ editorFieldText(key) }}</template>
          </span>
        </label>
      </div>
      <div class="modal-actions">
        <button class="primary" id="candEditorApplyBtn" @click="scrapeStore.confirmCandEditor()">{{ scrapeStore.candEditorApplyLabel }}</button>
        <button id="candEditorCancelBtn" @click="scrapeStore.closeCandEditor()">取消</button>
        <span id="candEditorHint" class="scrape-hint"></span>
      </div>
    </template>
  </ModalShell>
</template>