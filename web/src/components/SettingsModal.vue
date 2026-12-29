<script setup>
// 设置弹窗（原 web.go renderSettingsModal js:3078-3546 移植）。
// 左侧导航（音乐库/飞牛音乐/刮削/音频/日志与历史）+ 右侧滚动分区；点击导航滚动到对应分区，
// 滚动时高亮当前可视分区（原 scrollToSectionTab/setSpy 照抄，简化为 scrollIntoView + 滚动监听）。
// 除飞牛登录/音乐库目录外全部修改后自动保存（防抖在 store 内）。
import { ref, onMounted, onBeforeUnmount } from 'vue'
import ModalShell from './ModalShell.vue'
import { useSettingsStore } from '../stores/settings.js'
import { useLogsStore } from '../stores/logs.js'
import { useHistoryStore } from '../stores/history.js'

const settingsStore = useSettingsStore()
const logsStore = useLogsStore()
const historyStore = useHistoryStore()

const TABS = [
  { key: 'lib', label: '音乐库', icon: 'ri-folder-settings-line' },
  { key: 'fn', label: '飞牛音乐', icon: 'ri-music-2-fill' },
  { key: 'scrape', label: '刮削', icon: 'ri-magic-line' },
  { key: 'audio', label: '音频', icon: 'ri-volume-up-line' },
  { key: 'log', label: '日志与历史', icon: 'ri-file-text-line' },
]
const sectionRefs = {} // key -> HTMLElement
function setSectionRef(key) { return (el) => { sectionRefs[key] = el } }

// 点击导航：滚动到对应分区（原 scrollToSectionTab）
function scrollToTab(tab) {
  const sec = sectionRefs[tab]
  if (!sec) return
  sec.scrollIntoView({ behavior: 'smooth', block: 'start' })
  settingsStore.activeTab = tab
}

// 滚动跟随高亮（原 setSpy：可视顶缘 70px 内最后一个分区；滚到底高亮最后一个）
let spyPending = false
let scrollTarget = -1
let scrollLockTimer = null
function onContentScroll() {
  const content = contentEl.value
  if (!content) return
  if (scrollTarget >= 0) {
    // 简化版锁定：平滑滚动期间保持点击高亮（400ms 后解锁）
    if (Math.abs(content.scrollTop - scrollTarget) <= 2) { scrollTarget = -1 }
    else return
  }
  if (spyPending) return
  spyPending = true
  requestAnimationFrame(() => {
    spyPending = false
    const edge = content.getBoundingClientRect().top + 70
    let best = ''
    for (const t of TABS) {
      const sec = sectionRefs[t.key]
      if (sec && sec.getBoundingClientRect().top <= edge) best = t.key
    }
    if (content.scrollTop >= content.scrollHeight - content.clientHeight - 2 && TABS.length) {
      best = TABS[TABS.length - 1].key
    }
    if (best) settingsStore.activeTab = best
  })
}
function lockScroll(target) {
  scrollTarget = target
  clearTimeout(scrollLockTimer)
  scrollLockTimer = setTimeout(() => { scrollTarget = -1; scrollLockTimer = null }, 1000)
}

const contentEl = ref(null)
function scrollToTabWithLock(tab) {
  const sec = sectionRefs[tab]
  if (!sec || !contentEl.value) { scrollToTab(tab); return }
  const top = Math.max(0, sec.getBoundingClientRect().top - contentEl.value.getBoundingClientRect().top + contentEl.value.scrollTop - 6)
  lockScroll(top)
  try { contentEl.value.scrollTo({ top, behavior: 'smooth' }) } catch { contentEl.value.scrollTop = top; scrollTarget = -1 }
  settingsStore.activeTab = tab
}

onMounted(() => {
  if (contentEl.value) contentEl.value.addEventListener('scroll', onContentScroll, { passive: true })
})
onBeforeUnmount(() => {
  if (contentEl.value) contentEl.value.removeEventListener('scroll', onContentScroll)
})

// 权重输入：更新总和提示 + 自动保存（原 updateWeightSum + bindScrapeAutoSave）
function onWeightInput() {
  settingsStore.scheduleScrapeSave()
}
function weightLabel(w) {
  const { ok, sum } = settingsStore.weightSum
  return ok ? ('权重总和：' + sum) : '权重必须为非负数字'
}

function openLogs() { logsStore.openLogs('scan') }
function openHistory() { historyStore.openModal() }
</script>

<template>
  <ModalShell :open="settingsStore.settingsOpen" title="设置" overlay-class="modal" box-class="modal-fixed" @close="settingsStore.close()">
    <template #body>
      <div v-if="settingsStore.settingsLoading" class="settings-loading"><span class="ma-spinner"></span><span>加载设置...</span></div>
      <div v-else-if="settingsStore.settingsError" class="settings-error">
        <div class="fn-error">{{ settingsStore.settingsError }}</div>
        <div class="modal-actions"><button @click="settingsStore.retry()">重试</button></div>
      </div>
      <div v-else class="settings-layout">
        <div class="settings-nav" id="setNav">
          <button v-for="t in TABS" :key="t.key" type="button" :data-tab="t.key" :class="{ active: settingsStore.activeTab === t.key }" @click="scrollToTabWithLock(t.key)">
            <i class="iconfont" :class="t.icon"></i>{{ t.label }}
          </button>
        </div>
        <div class="settings-content" id="setContent" ref="contentEl">
          <!-- 音乐库目录 -->
          <div class="settings-section" data-tab="lib" :ref="setSectionRef('lib')">
            <div class="settings-title">音乐库目录</div>
            <div class="set-lib-row">
              <input id="setLibPath" v-model="settingsStore.libPath" placeholder="例如 /vol1/1000/音乐" @input="settingsStore.scheduleLibApply()" @blur="settingsStore.flushLibApply()">
              <button id="setLibBrowseBtn" :disabled="settingsStore.browseBusy || settingsStore.libApplying" :aria-busy="settingsStore.browseBusy" title="弹出飞牛文件选择框，选择音乐库文件夹" @click="settingsStore.browseLibrary()"><span v-if="settingsStore.browseBusy" class="ma-spinner"></span><i v-else class="iconfont ri-folder-settings-line"></i> {{ settingsStore.browseBusy ? '选择中...' : '选择' }}</button>
              <button id="setLibPermBtn" :disabled="settingsStore.permChecking" :aria-busy="settingsStore.permChecking" title="检测音乐库目录是否可读写" @click="settingsStore.checkPerm()"><span v-if="settingsStore.permChecking" class="ma-spinner"></span><i v-else class="iconfont ri-shield-check-line"></i> {{ settingsStore.permChecking ? '检测中...' : '授权检测' }}</button>
              <span id="setLibStatus" :class="settingsStore.libStatusClass">{{ settingsStore.libStatusMsg }}</span>
            </div>
          </div>
          <!-- 飞牛账号配置 -->
          <div class="settings-section" data-tab="fn" :ref="setSectionRef('fn')">
            <div class="settings-title">飞牛账号配置</div>
            <div class="settings-grid">
              <label>账号<input id="setFnUser" v-model="settingsStore.fnUser" placeholder="飞牛音乐独立账号"></label>
              <label>密码<input id="setFnPass" type="password" v-model="settingsStore.fnPass" :placeholder="settingsStore.fnConfig && settingsStore.fnConfig.has_password ? '已保存，留空保持不变' : '请输入密码'"></label>
            </div>
            <div class="modal-actions" style="margin-top:8px">
              <button class="primary" id="setFnSaveBtn" :disabled="settingsStore.fnLoggingIn" :aria-busy="settingsStore.fnLoggingIn" @click="settingsStore.fnLogin()"><span v-if="settingsStore.fnLoggingIn" class="ma-spinner"></span><i v-else class="iconfont ri-login-box-line"></i> {{ settingsStore.fnLoggingIn ? '登录中...' : '登录' }}</button>
              <span id="setFnStatus" class="scrape-hint">{{ settingsStore.fnStatusMsg }}</span>
            </div>
          </div>
          <!-- 刮削数据库 + 打分权重 -->
          <div class="settings-section" data-tab="scrape" :ref="setSectionRef('scrape')">
            <div class="settings-title">使用的刮削数据库</div>
            <div class="settings-check-list">
              <label v-for="p in settingsStore.availableProviders" :key="p.id" class="settings-check">
                <input type="checkbox" class="set-provider" :value="p.id" v-model="settingsStore.providers" @change="settingsStore.scheduleScrapeSave()"> {{ p.label || p.id }}
              </label>
            </div>
            <div class="settings-title">歌词 / 元数据打分权重</div>
            <div class="settings-weights">
              <label>标题权重<input type="number" id="setWTitle" min="0" step="1" v-model.number="settingsStore.weights.title" @input="onWeightInput()"></label>
              <label>歌手权重<input type="number" id="setWArtist" min="0" step="1" v-model.number="settingsStore.weights.artist" @input="onWeightInput()"></label>
              <label>封面权重<input type="number" id="setWCover" min="0" step="1" v-model.number="settingsStore.weights.cover" @input="onWeightInput()"></label>
              <label>歌词权重<input type="number" id="setWLyrics" min="0" step="1" v-model.number="settingsStore.weights.lyrics" @input="onWeightInput()"></label>
            </div>
            <div class="settings-hint" id="setWeightSum">{{ weightLabel() }}</div>
            <div class="modal-actions" style="margin-top:10px"><span id="setScrapeStatus" class="scrape-hint">{{ settingsStore.scrapeStatus }}</span></div>
            <div class="settings-title">AcoustID 指纹识别</div>
            <div class="settings-hint" style="margin-bottom:6px">配置 AcoustID API Key 后，指纹刮削在库内未找到匹配时会调用 AcoustID 在线识别；留空则仅使用库内指纹匹配。修改后自动保存。</div>
            <div class="set-lib-row">
              <input id="setAcoustIDKey" v-model="settingsStore.acoustIDKey" placeholder="粘贴 AcoustID API Key" autocomplete="off" spellcheck="false" @input="settingsStore.scheduleAcoustIDSave()">
              <button id="setAcoustIDApplyBtn" type="button" title="在新窗口打开 AcoustID Key 申请页面" @click="settingsStore.openAcoustIDApply()"><i class="iconfont ri-external-link-line"></i> 申请 Key</button>
              <button id="setAcoustIDTestBtn" type="button" title="测试 AcoustID 服务的连通性" :disabled="settingsStore.acoustIDTestBusy" @click="settingsStore.testAcoustIDConnectivity()"><i class="iconfont ri-wifi-line"></i> 测试连接</button>
              <span id="setAcoustIDStatus" class="scrape-hint acoustid-status" :class="{ ok: settingsStore.acoustIDTestTone === 'ok', warn: settingsStore.acoustIDTestTone === 'err' }">{{ settingsStore.acoustIDStatus }}</span>
            </div>
          </div>
          <!-- 音频：码率 / 重复保留策略 -->
          <div class="settings-section" data-tab="audio" :ref="setSectionRef('audio')">
            <div class="settings-title">播放码率</div>
            <div class="settings-check-list" id="setBitrateList">
              <label v-for="kb in settingsStore.bitrateOptions" :key="kb" class="settings-check">
                <input type="radio" name="setBitrate" class="set-bitrate" :value="Number(kb)" v-model.number="settingsStore.bitrate" @change="settingsStore.scheduleAudioSave()"> {{ kb }} kbps
              </label>
            </div>
            <div class="modal-actions" style="margin-top:10px"><span id="setAudioStatus" class="scrape-hint">{{ settingsStore.audioStatus }}</span></div>
            <div class="settings-title">重复保留策略</div>
            <div class="settings-check-list">
              <label v-for="dv in settingsStore.dupPriorityOptions" :key="dv" class="settings-check">
                <input type="radio" name="setDupPriority" class="set-dup-priority" :value="dv" v-model="settingsStore.dupPriority" @change="settingsStore.scheduleAudioSave()"> {{ settingsStore.dupPriorityLabels[dv] || dv }}
              </label>
            </div>
            <div class="settings-hint" id="setDupPriorityDesc">{{ settingsStore.dupPriorityDesc }}。用于「重复检测」的建议保留推荐，仍可手动调整勾选。</div>
            <div class="settings-title" style="margin-top:16px">低质音频识别</div>
            <div class="settings-hint" style="margin-bottom:6px">勾选后「低质清理」页面会按这些条件识别歌曲；仅用于标记和筛选，删除仍需手动确认。全部取消勾选则关闭识别。</div>
            <div class="settings-hint" style="margin:8px 0 4px;font-weight:600">音质与时长</div>
            <div class="settings-check-list settings-check-list-column" id="setLowQualityQualityList">
              <label v-for="o in settingsStore.lowQualityQualityOptions" :key="o.code" class="settings-check" style="align-items:flex-start">
                <input type="checkbox" class="set-low-quality" :value="o.code" v-model="settingsStore.lowQualityFilters" @change="settingsStore.scheduleLowQualitySave()">
                <span>{{ o.label }}<span class="muted" style="font-size:11px"> —— {{ o.description }}</span></span>
              </label>
            </div>
            <div class="settings-hint" style="margin:8px 0 4px;font-weight:600">版本类型</div>
            <div class="settings-check-list settings-check-list-column" id="setLowQualityVersionList">
              <label v-for="o in settingsStore.lowQualityVersionOptions" :key="o.code" class="settings-check" style="align-items:flex-start">
                <input type="checkbox" class="set-low-quality" :value="o.code" v-model="settingsStore.lowQualityFilters" @change="settingsStore.scheduleLowQualitySave()">
                <span>{{ o.label }}<span class="muted" style="font-size:11px"> —— {{ o.description }}</span></span>
              </label>
            </div>
            <div class="modal-actions" style="margin-top:10px"><span id="setLowQualityStatus" class="scrape-hint">{{ settingsStore.lowQualityStatus }}</span></div>
          </div>
          <!-- 日志与历史 + 自动清理 -->
          <div class="settings-section" data-tab="log" :ref="setSectionRef('log')">
            <div class="settings-title">日志与历史</div>
            <div class="modal-actions" style="margin-top:0">
              <button id="setLogsBtn" @click="openLogs()"><i class="iconfont ri-file-text-line"></i> 查看日志</button>
              <button id="setHistoryBtn" @click="openHistory()"><i class="iconfont ri-history-line"></i> 操作历史</button>
            </div>
            <div class="settings-title">自动清理</div>
            <div class="settings-hint" style="margin-bottom:6px">按「移入回收站 / 记录操作」的时间，自动清理过期的操作记录与回收站文件；选「不自动清理」则永不自动清理。清空操作历史只删除记录，回收站文件不受影响。保存后清理会延后执行，避免误选导致立即清理。</div>
            <div class="settings-check-list">
              <label v-for="rd in settingsStore.retentionOptions" :key="rd" class="settings-check">
                <input type="radio" name="setHistoryRetention" class="set-hist-retention" :value="Number(rd)" v-model.number="settingsStore.retentionDays" @change="settingsStore.scheduleHistSave()"> {{ settingsStore.RETENTION_LABELS[String(rd)] || (String(rd) + ' 天') }}
              </label>
            </div>
            <div class="modal-actions" style="margin-top:10px"><span id="setHistRetentionStatus" class="scrape-hint">{{ settingsStore.histStatus }}</span></div>
          </div>
        </div>
      </div>
    </template>
  </ModalShell>
</template>