// 整理归档 store（原 openOrganize/orgPreviewBtn/orgApplyBtn js:6568-6647 移植）。
// POST /api/organize/preview {template} → 计划预览；POST /api/organize/apply {template}（进行中 409）；
// GET /api/organize/progress 轮询（usePoll，250ms 语义映射到 seq）；完成后 songsStore.reload()。
import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '../api/client.js'
import { usePoll } from '../composables/usePoll.js'
import { appConfirm } from '../composables/useDialog.js'
import { setStatus } from '../composables/useToast.js'
import { useSongsStore } from './songs.js'

// orgPresets 照抄 web.go:6535
export const orgPresets = [
  { label: '歌手 / 专辑 / 歌手 - 歌名', tpl: '{artist}/{album}/{artist} - {title}.{ext}' },
  { label: '歌手 / 专辑 / 曲目号 - 歌名', tpl: '{artist}/{album}/{track} - {title}.{ext}' },
  { label: '歌手 - 专辑 / 曲目号 - 歌名', tpl: '{artist} - {album}/{track} - {title}.{ext}' },
  { label: '歌手 / 年份 - 专辑 / 歌手 - 歌名', tpl: '{artist}/{year} - {album}/{artist} - {title}.{ext}' },
  { label: '专辑 / 曲目号 - 歌名', tpl: '{album}/{track} - {title}.{ext}' },
  { label: '歌手 / 歌名', tpl: '{artist}/{title}.{ext}' },
  { label: '歌手 / 专辑 / 保留原文件名', tpl: '{artist}/{album}/{filename}.{ext}' },
  { label: '自定义模板', tpl: 'custom' },
]

// orgSample/orgExample 照抄 web.go:6545-6556
const orgSample = { artist: '周杰伦', album: '范特西', title: '简单爱', year: '2001', track: '03', disc: '01', ext: 'flac', format: 'flac', filename: '简单爱 (1)' }

export function orgExample(tpl) {
  let out = String(tpl || '')
  if (!out.trim()) out = '{artist}/{album}/{artist} - {title}.{ext}'
  for (const k in orgSample) {
    out = out.split('{' + k + '}').join(orgSample[k])
  }
  out = out.replace(/[\\:*?"<>|]/g, '_').replace(/^\/+/, '')
  return out
}

export const useOrganizeStore = defineStore('organize', () => {
  const open = ref(false)
  const presetIdx = ref(0)
  const template = ref(orgPresets[0].tpl)

  // 预览状态
  const previewLoading = ref(false)
  const previewError = ref('')
  const previewHint = ref('') // 照抄：模板变化时「模板已更新/已修改，请重新预览」
  const preview = ref(null) // {total,unchanged,conflicts,suffixed,truncated,changes:[{from,to,conflict,autosuffix,reason,title}]}

  // 应用状态（照抄 orgUpdateBar/orgPoll 语义）
  const applyRunning = ref(false)
  const applyPct = ref(0)
  const applyInfo = ref('准备中...')
  const applyResult = ref('') // 完成文案（ok）
  const applyErrors = ref([]) // [{path,error}]
  const applyFailed = ref('') // 失败文案（warn）
  const poll = usePoll({ interval: 250 })
  let pollSeen = false // 照抄 orgSeen：见过 running 后才认 done

  function openModal() {
    open.value = true
    preview.value = null
    previewError.value = ''
    previewHint.value = ''
    applyRunning.value = false
    applyPct.value = 0
    applyInfo.value = '准备中...'
    applyResult.value = ''
    applyErrors.value = []
    applyFailed.value = ''
  }

  function closeModal() {
    open.value = false
    poll.stop()
    applyRunning.value = false
  }

  function setPreset(idx) {
    const p = orgPresets[idx]
    if (p && p.tpl !== 'custom') template.value = p.tpl
    presetIdx.value = idx
    preview.value = null
    previewError.value = ''
    previewHint.value = '模板已更新，请重新预览' // 照抄 presetEl.onchange
  }

  function setTemplate(tpl) {
    template.value = tpl
    // 照抄 updateOrgExample：模板变化时同步 preset 下拉；结果区提示重新预览
    presetIdx.value = orgPresets.findIndex((p) => p.tpl === tpl)
    if (presetIdx.value < 0) presetIdx.value = orgPresets.length - 1
    preview.value = null
    previewError.value = ''
    previewHint.value = '模板已修改，请重新预览' // 照抄 tplEl.oninput
  }

  // preview：照抄 orgPreviewBtn（POST body {template}；j.error 抛出）
  async function previewPlan() {
    if (previewLoading.value || applyRunning.value) return
    previewLoading.value = true
    previewError.value = ''
    previewHint.value = ''
    try {
      const r = await api('/api/organize/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ template: template.value }),
      })
      const j = await r.json()
      if (j.error) throw new Error(j.error)
      preview.value = j
    } catch (e) {
      previewError.value = String((e && e.message) || e)
      preview.value = null
    } finally {
      previewLoading.value = false
    }
  }

  function progressInfo(st) {
    // 照抄 orgUpdateBar 文案
    if (st.finalizing && !st.done) return '文件已全部移动，正在更新索引与数据库…'
    return '已处理 ' + st.processed + ' / ' + st.total + ' 首，已移动 ' + st.moved + ' 个'
  }

  function updateBar(st) {
    const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round((st.processed * 100) / st.total))) : 0
    applyPct.value = pct
    applyInfo.value = progressInfo(st)
  }

  // apply：照抄 orgApplyBtn——appConfirm 确认 → 进度条 + 轮询 + POST apply；409 进行中提示照抄
  let applyGuard = false
  async function applyPlan() {
    if (applyRunning.value || previewLoading.value || applyGuard) return
    applyGuard = true
    let ok = false
    try {
      ok = await appConfirm('确认按模板移动/重命名文件？移动后可通过操作历史撤销。', { title: '整理归档', okText: '执行整理' })
    } finally {
      applyGuard = false
    }
    if (!ok) return
    setStatus('整理执行中...')
    applyRunning.value = true
    applyPct.value = 0
    applyInfo.value = '准备中...'
    applyResult.value = ''
    applyErrors.value = []
    applyFailed.value = ''
    pollSeen = false

    // 轮询 /api/organize/progress（照抄 orgPoll：running 时更新进度条；done 且已见过 running 才停止）
    poll.start(
      (mySeq) =>
        api('/api/organize/progress').then((r) => r.json()).then((st) => ({ done: false, data: st, seq: mySeq })),
      {
        onResult: (res) => {
          if (res.data && res.data.running) {
            pollSeen = true
            updateBar(res.data)
          } else if (res.data && res.data.done && pollSeen) {
            updateBar(res.data)
            poll.stop()
          }
        },
      }
    )

    try {
      const r = await api('/api/organize/apply', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ template: template.value }),
      })
      const j = await r.json()
      if (j.error) throw new Error(j.error) // 409：整理正在进行中，请稍候再试（照抄）
      poll.stop()
      applyRunning.value = false
      applyPct.value = 100
      const msg =
        '整理完成: 移动 ' + (j.moved || 0) + ' 个' +
        (j.suffixed ? '，同名自动命名 ' + j.suffixed + ' 个' : '') +
        (j.conflicts_skipped ? '，跳过冲突 ' + j.conflicts_skipped + ' 个' : '') +
        (j.errors && j.errors.length ? '，错误 ' + j.errors.length + ' 个' : '')
      setStatus(msg)
      applyResult.value = msg
      applyErrors.value = j.errors || []
      await refreshSongs() // 照抄 reloadSongs()
    } catch (e) {
      poll.stop()
      applyRunning.value = false
      applyFailed.value = '整理失败: ' + String((e && e.message) || e)
      setStatus(applyFailed.value)
    }
  }

  // 完成后刷新曲库（照抄 reloadSongs()）
  async function refreshSongs() {
    const songsStore = useSongsStore()
    await songsStore.reload()
  }

  return {
    open, presetIdx, template,
    previewLoading, previewError, preview, previewHint,
    applyRunning, applyPct, applyInfo, applyResult, applyErrors, applyFailed,
    openModal, closeModal, setPreset, setTemplate, previewPlan, applyPlan, refreshSongs,
  }
})

