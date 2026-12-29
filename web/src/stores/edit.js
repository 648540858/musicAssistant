// 编辑弹窗 store（原 web.go openEdit/renderEditModal/editFieldBaseline/resetEditField/
// saveEditedSong/selectEditCandidate/scrapeIntoEdit/saveEditDraft/uploadCover/backToEdit/
// refreshEditAfterPlayerScrape js:4172-4534、5192、5871-5934 移植）。
// 状态照抄 js:4172-4176：editScrape/editChosen/editCoverFromCandidate/editDraft/currentEditData。
// 弹窗内第二视图「添加到飞牛歌单」照抄 openFnPlaylistPicker js:3496（原码复用 #modal，
// 故 EditModal.vue 内视图切换，而非独立组件）。
import { defineStore } from 'pinia'
import { reactive, ref, computed } from 'vue'
import { api, json, base } from '../api/client.js'
import { setStatus, showToast } from '../composables/useToast.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { useSongsStore } from './songs.js'
import { usePlayerStore } from './player.js'
import { useFnMusicStore } from './fnmusic.js'
import { useScrapeStore } from './scrape.js'
import { fmtBytes, fmtEditDate, fileTitleFromPath } from '../utils/format.js'

// 表单字段（照抄 names 数组 js:4275/4452）
export const EDIT_NAMES = ['title', 'artist', 'album', 'year', 'track', 'disc', 'lyrics', 'coverUrl']
// 刮削搜索字段（照抄 js:4517/4750）
export const SCRAPE_FIELDS = ['title', 'artist', 'album', 'year', 'track', 'disc']
// 编辑弹窗字段行（照抄 renderEditModal row 调用顺序：名称/专辑/歌手/年份/歌曲序号/光盘序号）
export const EDIT_FIELD_ROWS = [
  ['title', '名称'],
  ['album', '专辑'],
  ['artist', '歌手'],
  ['year', '年份'],
  ['track', '歌曲序号'],
  ['disc', '光盘序号'],
]

export const useEditStore = defineStore('edit', () => {
  const songsStore = useSongsStore()
  const playerStore = usePlayerStore()
  const fnStore = useFnMusicStore()

  // ---- 弹窗状态 ----
  const open = ref(false)
  const view = ref('edit') // 'edit' | 'picker'（歌单选择视图，原码复用 #modal）

  // ---- currentEditData（照抄 js:4176）----
  const path = ref('')
  const song = ref({})
  const tag = ref({})
  const sources = ref({})
  const loading = ref(false)
  const lyricsLoadError = ref('') // /api/song 失败时 ed_lyrics placeholder（js:4199）

  // ---- 表单字段（ed_* 输入框值；Vue 版由 v-model 直接绑定）----
  const fields = reactive({ title: '', artist: '', album: '', year: '', track: '', disc: '', lyrics: '', coverUrl: '' })

  // ---- 瞬态状态（照抄 js:4172-4175）----
  const editScrape = ref(null) // 刮削候选副本（selectEditCandidate 读取）
  const editChosen = ref(-1) // 已选候选下标
  const editCoverFromCandidate = ref(null) // {provider,id,cover_url}
  const editDraft = ref(null) // saveEditDraft 草稿 {path, ...8 字段}

  // ---- 封面显示状态 ----
  const coverBust = ref(0) // 封面图 cache-bust（原每次 renderEditModal 用 Date.now()）
  const coverInputKey = ref(0) // 递增以重挂 file input（原 fileInput.value=''）
  const coverUploading = ref(false) // fileInput.disabled（原上传期间禁用）

  // ---- 底部操作条 ----
  const saveBusy = ref(false) // saveEditBtn.disabled（原「保存中...」）
  const deleteBusy = ref(false) // deleteSongBtn loading
  const saveHint = ref('') // saveEditHint 文案
  const canRepair = ref(false) // 当前文件可重新封装修复（容器无法写入标签）
  const repairBusy = ref(false) // 修复并保存进行中
  const scrapeHint = ref('点击刮削补充，在弹出的刮削结果中选择候选') // scrapeHint span

  // ---- 歌单选择视图（原 openFnPlaylistPicker js:3496）----
  const pickerLoading = ref(false)
  const pickerError = ref('')
  const pickerPath = ref('')
  const pickerName = ref('')
  const pickerCreating = ref(false) // fnCreatePlBtn2.disabled
  const pickerAddingGuid = ref('') // 正在添加的歌单 GUID（按钮/条目 loading 态）
  const pickerPlaylists = ref([])
  const pickerFromCard = ref(false) // 卡片「加入歌单」独立打开：关闭时直接关闭弹窗，不回编辑视图

  // ---- 计算属性 ----
  const coverPreviewUrl = computed(() => {
    const c = editCoverFromCandidate.value
    if (!c || !String(c.cover_url || '').trim()) return ''
    return base + '/api/coverPreview?provider=' + encodeURIComponent(c.provider || '') +
      '&id=' + encodeURIComponent(c.id || '') + '&cover_url=' + encodeURIComponent(c.cover_url)
  })
  // 封面框 src：候选预览优先，否则当前封面（照抄 ed_coverBox innerHTML 分支）
  const coverImgSrc = computed(() => {
    if (coverPreviewUrl.value) return coverPreviewUrl.value
    return song.value.hasCover ? (base + '/api/cover?path=' + encodeURIComponent(path.value) + '&t=' + coverBust.value) : ''
  })
  const lyricsLabel = computed(() => {
    if (loading.value) return '歌词（加载中...）'
    const len = String(fields.lyrics || '').length
    return len ? ('歌词（' + len + ' 字）') : '歌词（无）'
  })
  const lyricsPlaceholder = computed(() => {
    if (loading.value) return '正在加载完整歌词...'
    if (lyricsLoadError.value) return '歌词加载失败: ' + lyricsLoadError.value
    return '暂无歌词'
  })
  const favActive = computed(() => !!fnStore.isFavorite(path.value)) // Pinia 实例上 computed 已自动解包，不能再 .value
  const infoRows = computed(() => {
    const s = song.value || {}
    const br = (s.duration > 0 && s.size > 0) ? Math.round(s.size * 8 / 1000 / s.duration) + ' kbps' : '未知'
    const sr = (s.sampleRate > 0) ? (s.sampleRate / 1000).toFixed(1) + ' kHz' : '未知'
    return [
      ['码率：', br],
      ['采样率：', sr],
      ['文件大小：', fmtBytes(s.size)],
      ['格式：', s.format ? String(s.format).toUpperCase() : '未知'],
      ['添加日期：', (s.mtime > 0) ? fmtEditDate(s.mtime) : '未知'],
    ]
  })

  // 字段回退值（照抄 renderEditModal 各 row 的 fallback 参数）
  function fallbackOf(key) {
    const s = song.value || {}
    const t = tag.value || {}
    if (key === 'title') return t.title || s.title || fileTitleFromPath(path.value)
    if (key === 'album') return t.album || s.album
    if (key === 'artist') return t.artist || (s.unknownArtist ? '' : s.artist)
    if (key === 'year') return t.year || s.year
    if (key === 'track') return t.track || s.track
    if (key === 'disc') return t.disc || s.disc
    return ''
  }

  // fieldVal（照抄 js:4337）：草稿 > 加载期回退 > tag 值 > 回退
  function fieldVal(key, fb) {
    const d = editDraft.value
    if (d && d.path === path.value) return d[key]
    if (loading.value) return fb
    const tv = tag.value[key]
    return (tv !== undefined && tv !== '') ? tv : fb
  }

  // 按 fieldVal 语义重算全部表单字段（renderEditModal 重建表单的等价物）
  function recomputeFields() {
    for (const k of ['title', 'artist', 'album', 'year', 'track', 'disc']) {
      const v = fieldVal(k, fallbackOf(k))
      fields[k] = String(v == null ? '' : v)
    }
    const lyr = editDraft.value && editDraft.value.path === path.value
      ? editDraft.value.lyrics
      : (loading.value ? '' : String(tag.value.lyrics || ''))
    fields.lyrics = String(lyr || '')
    const d = editDraft.value
    fields.coverUrl = (d && d.path === path.value) ? String(d.coverUrl || '') : ''
  }

  // ---- openEdit（照抄 js:4178-4200）----
  function openEdit(p) {
    p = String(p || '')
    if (!p) return
    const cached = songsStore.getCachedSong(p)
    if (!cached) { setStatus('未找到歌曲'); return }
    // 照抄：editScrape=null; editChosen=-1; editCoverFromCandidate=null; editDraft=null
    editScrape.value = null
    editChosen.value = -1
    editCoverFromCandidate.value = null
    editDraft.value = null
    lyricsLoadError.value = ''
    view.value = 'edit'
    pickerFromCard.value = false
    songsStore.selectSong(p, false) // selectCard(p, false)
    path.value = p
    song.value = cached
    tag.value = {}
    sources.value = cached.sources || {}
    loading.value = true
    saveHint.value = ''
    canRepair.value = false
    repairBusy.value = false
    scrapeHint.value = '点击刮削补充，在弹出的刮削结果中选择候选'
    coverInputKey.value++ // 重挂封面 file input（原 input.value=''）
    recomputeFields() // 加载态：字段取 song 回退值
    open.value = true
    api('/api/song?path=' + encodeURIComponent(p)).then(json).then((j) => {
      if (!open.value || path.value !== p) return // 原 modal hidden 守卫
      const s = j.song || cached
      song.value = s
      tag.value = j.tag || {}
      sources.value = j.sources || {}
      loading.value = false
      canRepair.value = !!(j.canRepair && j.tag && j.tag.supportedWrite === false)
      recomputeFields() // 照抄 renderEditModal(p,s,tag,false) 重建表单
    }).catch((e) => {
      const msg = String((e && e.message) || e)
      setStatus('加载标签与歌词失败: ' + msg)
      lyricsLoadError.value = msg
    })
  }

  // ---- saveEditDraft（照抄 js:4275）----
  function saveDraft() {
    const d = { path: path.value }
    for (const n of EDIT_NAMES) d[n] = String(fields[n] || '')
    editDraft.value = d
  }

  // ---- editFieldBaseline（照抄 js:4369）----
  function fieldBaseline(field) {
    const s = song.value || {}
    const t = tag.value || {}
    const tv = (k) => ((t[k] !== undefined && t[k] !== '') ? String(t[k]) : '')
    if (field === 'title') return tv('title') || String(s.title || '') || fileTitleFromPath(path.value)
    if (field === 'artist') return tv('artist') || (s.unknownArtist ? '' : String(s.artist || ''))
    if (field === 'album') return tv('album') || String(s.album || '')
    if (field === 'year') return tv('year') || String(s.year || '')
    if (field === 'track') return tv('track') || String(s.track || '')
    if (field === 'disc') return tv('disc') || String(s.disc || '')
    if (field === 'lyrics') return tv('lyrics')
    if (field === 'coverUrl') return ''
    return ''
  }

  // ---- resetEditField（照抄 js:4384）----
  function resetField(field) {
    if (!field) return
    const val = String(fieldBaseline(field) || '')
    if (Object.prototype.hasOwnProperty.call(fields, field)) fields[field] = val
    if (field === 'lyrics' && !val) lyricsLoadError.value = '' // 原 ta.placeholder='暂无歌词'
    if (field === 'coverUrl') {
      editCoverFromCandidate.value = null // 原：回滚封面候选
      coverBust.value = Date.now() // 原：ed_coverBox innerHTML 重建
      coverInputKey.value++ // 原：fileInput.value=''
    }
    const d = editDraft.value
    if (d && d.path === path.value) d[field] = val
    showToast('已重置为当前元数据')
  }

  // ---- uploadCover（照抄 js:5912 + fileInput.onchange js:4349）----
  async function uploadCover(file) {
    const p = path.value
    if (!p || !file) return
    editCoverFromCandidate.value = null // 原 onchange 先清空候选封面
    coverUploading.value = true // 原 fileInput.disabled=true
    const fd = new FormData()
    fd.append('file', file, file.name || 'cover.jpg')
    setStatus('上传封面中...')
    try {
      const r = await api('/api/cover/upload?path=' + encodeURIComponent(p), { method: 'POST', body: fd })
      await json(r) // !r.ok 时抛出 j.error
      const cached = songsStore.getCachedSong(p)
      if (cached) cached.hasCover = true // 原 songCache[p].hasCover=true
      song.value = Object.assign({}, song.value || {}, { hasCover: true })
      coverBust.value = Date.now() // 原 ed_coverBox 换为新封面图
      coverInputKey.value++ // 原 input.value=''
      setStatus('封面已更新')
      await songsStore.reload() // 原 reloadSongs()
    } catch (e) {
      const msg = String((e && e.message) || e)
      setStatus('上传封面失败: ' + msg)
      appAlert('上传封面失败: ' + msg)
    } finally {
      coverUploading.value = false // 原 then/catch 里 fileInput.disabled=false
    }
  }

  // ---- 表单 -> URLSearchParams（编辑保存与修复保存共用）----
  function buildEditForm() {
    const form = new URLSearchParams()
    form.append('path', path.value)
    for (const n of EDIT_NAMES) {
      const v = String(fields[n] || '')
      if (v !== '') form.append(n, v)
    }
    form.append('overwrite', 'all')
    const cand = editCoverFromCandidate.value
    if (cand) {
      form.append('coverProvider', cand.provider || '')
      form.append('coverId', cand.id || '')
      form.append('coverUrl', cand.cover_url || '')
    }
    return form
  }

  function applyEditSavedSong(j, repaired) {
    if (j.song) {
      songsStore.updateSong(j.song) // updateCardFromSong
      song.value = j.song
      const t = Object.assign({}, tag.value || {})
      // 照抄：for k<names.length-1（7 个字段，不含 coverUrl）取表单值
      for (let k = 0; k < EDIT_NAMES.length - 1; k++) t[EDIT_NAMES[k]] = String(fields[EDIT_NAMES[k]] || '')
      if (repaired) t.supportedWrite = true
      tag.value = t
      coverBust.value = Date.now()
      fields.coverUrl = ''
    }
    // 修复会改变容器与歌曲信息，重新拉取列表确保卡片（及当前筛选结果）同步刷新
    if (repaired) songsStore.reload()
  }

  // ---- saveEditedSong（照抄 js:4452）----
  async function saveEdit() {
    const p = path.value
    if (!p || saveBusy.value || repairBusy.value) return
    const form = buildEditForm()
    saveBusy.value = true
    saveHint.value = ''
    setStatus('保存中...')
    try {
      const r = await api('/api/edit', {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' },
        body: form.toString(),
      })
      const j = await json(r)
      setStatus(j.noop ? '没有变化' : '保存完成')
      saveHint.value = j.noop ? '没有变化' : '保存成功'
      editDraft.value = null
      editCoverFromCandidate.value = null
      applyEditSavedSong(j, false)
      closeEdit()
      showToast(j.noop ? '没有变化' : '保存成功')
    } catch (e) {
      const msg = String((e && e.message) || e)
      if (e && e.repairRequired) {
        const ok = await appConfirm(
          '保存失败: ' + msg + '\n\n该文件容器无法写入标签，但音频可以解码。是否重新封装为 FLAC 并写入当前信息？\n原文件会备份到回收站，文件较大时可能需要较长时间。',
          { title: '修复文件并保存', okText: '修复并保存', cancelText: '取消' }
        )
        if (ok) {
          await performRepair(form)
          return
        }
        saveHint.value = '保存失败（未修复）'
        setStatus('已取消修复，原文件未改动')
        return
      }
      saveHint.value = '保存失败'
      setStatus('保存失败: ' + msg)
      appAlert('保存失败: ' + msg)
    } finally {
      saveBusy.value = false
    }
  }

  async function performRepair(form) {
    repairBusy.value = true
    saveHint.value = '正在重新封装为 FLAC...'
    setStatus('修复中...')
    try {
      const r = await api('/api/repair', {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' },
        body: form.toString(),
      })
      const j = await json(r)
      saveHint.value = '修复成功'
      editDraft.value = null
      editCoverFromCandidate.value = null
      canRepair.value = false
      applyEditSavedSong(j, true)
      closeEdit()
      showToast('修复并保存成功')
      setStatus('修复并保存完成')
    } catch (e) {
      const msg = String((e && e.message) || e)
      saveHint.value = '修复失败'
      setStatus('修复失败: ' + msg)
      appAlert('修复失败: ' + msg)
    } finally {
      repairBusy.value = false
    }
  }

  // 单独“修复文件”按钮入口：使用当前表单字段确认后重新封装并写入
  async function repairFile() {
    const p = path.value
    if (!p || repairBusy.value || saveBusy.value) return
    const ok = await appConfirm(
      '是否将该文件重新封装为合法 FLAC 并写入当前信息？\n原文件会备份到回收站，文件较大时可能需要较长时间。',
      { title: '修复文件', okText: '修复并保存', cancelText: '取消' }
    )
    if (!ok) return
    const form = buildEditForm()
    saveBusy.value = true
    try {
      await performRepair(form)
    } finally {
      saveBusy.value = false
    }
  }

  // ---- selectEditCandidate（照抄 js:4494；skipClose 由 scrape.js 传入 true）----
  function selectEditCandidate(idx, skipClose) {
    const list = editScrape.value
    if (!list || !list[idx]) return
    editChosen.value = idx
    const c = list[idx]
    const setVal = (k, v) => { if (v !== undefined && v !== null && String(v).trim() !== '') fields[k] = String(v) }
    setVal('title', c.title)
    setVal('artist', c.artist)
    setVal('album', c.album)
    setVal('year', c.year)
    setVal('track', c.track)
    setVal('disc', c.disc)
    if (c.lyrics) {
      fields.lyrics = String(c.lyrics) // 歌词标签由 lyricsLabel 计算属性承担
    }
    if (String(c.cover_url || '').trim() !== '') {
      editCoverFromCandidate.value = { provider: c.provider, id: c.id, cover_url: c.cover_url }
      fields.coverUrl = String(c.cover_url)
      // 封面预览图由 coverImgSrc 计算属性承担（原 box.innerHTML=preview）
    } else {
      editCoverFromCandidate.value = null
    }
    scrapeHint.value = '已选择候选：' + (c.title || '-') + ' - ' + (c.artist || '-') + '（整套信息已填入，点击保存写入）'
    if (!skipClose) {
      const scrapeStore = useScrapeStore()
      scrapeStore.closeScrapeModal()
    }
  }

  // ---- applyCandidateFieldsToEdit（照抄 js:4662；候选编辑器按勾选字段填入）----
  function applyCandidateFieldsToEdit(c, picked) {
    const p = path.value
    if (!p || !c) return
    const applied = []
    const TEXT = [['title', '标题'], ['artist', '歌手'], ['album', '专辑'], ['year', '年份'], ['track', '曲目号'], ['disc', '碟号']]
    for (const [key, label] of TEXT) {
      if (!picked[key]) continue
      const v = (c[key] === undefined || c[key] === null) ? '' : String(c[key])
      if (String(v).trim() === '') continue
      fields[key] = v
      const d = editDraft.value
      if (d && d.path === p) d[key] = v
      applied.push(label)
    }
    if (picked.lyrics && c.lyrics !== undefined && c.lyrics !== null && String(c.lyrics).trim() !== '') {
      fields.lyrics = String(c.lyrics)
      const d = editDraft.value
      if (d && d.path === p) d.lyrics = String(c.lyrics)
      applied.push('歌词')
    }
    if (picked.cover && String(c.cover_url || '').trim() !== '') {
      editCoverFromCandidate.value = { provider: c.provider || '', id: c.id || '', cover_url: c.cover_url }
      fields.coverUrl = String(c.cover_url)
      const d = editDraft.value
      if (d && d.path === p) d.coverUrl = String(c.cover_url)
      applied.push('封面')
    }
    scrapeHint.value = '已按勾选字段填入表单：' + (applied.length ? applied.join('、') : '无变化')
    showToast('已填入所选字段')
  }

  // ---- scrapeIntoEdit（照抄 js:4517）----
  function scrapeIntoEdit() {
    const p = path.value
    if (!p) return
    saveDraft()
    const vals = {}
    for (const f of SCRAPE_FIELDS) vals[f] = String(fields[f] || '')
    const scrapeStore = useScrapeStore()
    scrapeStore.openScrapeResults(p, 'edit', vals)
  }

  // ---- playPreview（原 playPreviewBtn onclick js:4354）----
  function playPreview() {
    const p = path.value
    if (!p) return
    saveDraft() // 原 saveEditDraft(p)
    playerStore.openSong(p, { fromEdit: true })
  }

  // ---- backToEdit（照抄 js:5871）----
  function backToEdit() {
    const p = String((playerStore.data && playerStore.data.path) || playerStore.currentAudioPath || '')
    const editVisible = open.value
    playerStore.close() // closePlayer()
    if (!p) return
    if (editVisible && path.value === p) return // 编辑弹窗已打开同一首歌
    if (editVisible) closeEdit() // closeModal()
    const cached = songsStore.getCachedSong(p)
    if (cached) { openEdit(p); return }
    api('/api/song?path=' + encodeURIComponent(p)).then(json).then((j) => {
      songsStore.cacheSong(p, j.song || {})
      openEdit(p)
    }).catch((e) => setStatus('打开编辑失败: ' + String((e && e.message) || e)))
  }

  // ---- refreshAfterPlayerScrape（照抄 js:5192；player.close() 经 hooks.edit 调用）----
  function refreshAfterPlayerScrape(p) {
    editDraft.value = null
    editScrape.value = null
    editChosen.value = -1
    editCoverFromCandidate.value = null
    api('/api/song?path=' + encodeURIComponent(p)).then(json).then((j) => {
      const s = j.song || {}
      songsStore.cacheSong(p, s)
      song.value = s
      tag.value = j.tag || {}
      sources.value = j.sources || {}
      canRepair.value = !!(j.canRepair && j.tag && j.tag.supportedWrite === false)
      if (open.value && path.value === p) {
        loading.value = false
        lyricsLoadError.value = ''
        recomputeFields() // 原 renderEditModal(p, s, tag, false)
      }
    }).catch((e) => setStatus('刷新编辑表单失败: ' + String((e && e.message) || e)))
  }

  // ---- deleteCurrentSong（照抄 js:4426；deleteSongBtn）----
  async function deleteSong() {
    if (deleteBusy.value) return
    const p = path.value
    const cached = songsStore.getCachedSong(p)
    const name = cached ? (cached.title || p) : p
    const ok = await appConfirm('确认将“' + name + '”移入回收站？\n可在操作历史中撤销恢复。', { title: '删除文件', okText: '移入回收站', extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    const focusPath = songsStore.pickSelectionBeforeDelete([p])
    deleteBusy.value = true
    setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
    try {
      const r = await api('/api/delete?path=' + encodeURIComponent(p) + (permanent ? '&permanent=1' : ''), { method: 'POST' })
      await json(r)
      closeEdit() // 原 closeModal()
      songsStore.removeSongs([p]) // applyDeletedPaths
      setStatus((permanent ? '已彻底删除: ' : '已移入回收站: ') + p)
      if (focusPath) songsStore.selectSong(focusPath, true)
      else songsStore.selectSong('', false)
    } catch (e) {
      const msg = String((e && e.message) || e)
      setStatus('删除失败: ' + msg)
      appAlert('删除失败: ' + msg)
    } finally {
      deleteBusy.value = false
    }
  }

  // ---- 编辑弹窗内飞牛操作 ----
  function fnToggleFavorite() { fnStore.toggleFavorite(path.value) }

  // ---- openFnPlaylistPicker（照抄 js:3496；EditModal.vue 内 picker 视图）----
  async function openPlaylistPicker() {
    const p = path.value
    if (!fnStore.fnStatus.configured) { fnStore.openConfig(); return }
    if (!p) return
    view.value = 'picker'
    pickerPath.value = p
    pickerLoading.value = true
    pickerError.value = ''
    pickerName.value = ''
    pickerCreating.value = false
    pickerAddingGuid.value = ''
    try {
      await fnStore.loadPlaylists(true)
      pickerPlaylists.value = (fnStore.fnPlaylistsCache || []).map((pl) => Object.assign({}, pl))
    } catch (e) {
      pickerError.value = String((e && e.message) || e)
    } finally {
      pickerLoading.value = false
    }
  }
  function closePicker() {
    if (pickerFromCard.value) {
      // 原 openFnPlaylistPicker 为独立弹窗：成功后/关闭即 closeModal()
      pickerFromCard.value = false
      view.value = 'edit'
      open.value = false
      return
    }
    view.value = 'edit'
  }

  // 卡片「加入歌单」入口（原 openFnPlaylistPicker js:3504 独立弹窗语义；复用 picker 视图）
  async function openPlaylistPickerFor(p) {
    const pp = String(p || '')
    if (!fnStore.fnStatus.configured) { fnStore.openConfig(); return }
    if (!pp) return
    path.value = pp
    pickerFromCard.value = true
    open.value = true
    await openPlaylistPicker()
  }

  // 新建歌单并添加（原 fnCreatePlBtn2 onclick js:3521）
  async function pickerCreateAndAdd() {
    if (pickerCreating.value) return
    const name = String(pickerName.value || '').trim()
    if (!name) { showToast('请输入歌单名称'); return }
    pickerCreating.value = true
    let pls = null
    try {
      pls = await fnStore.createPlaylist(name, pickerPath.value) // 成功返回歌单数组（内部已 toast）
    } finally {
      pickerCreating.value = false
    }
    if (pls) closePicker() // 原 ok!==false → closeModal()
  }

  // 加入歌单（原 .fn-pick-add onclick js:3533）
  async function pickerAddTo(guid) {
    if (pickerAddingGuid.value) return
    pickerAddingGuid.value = String(guid || '')
    let ok = false
    try {
      ok = await fnStore.addToPlaylist(guid, pickerPath.value) // 成功返回 true（内部已 toast）
    } finally {
      pickerAddingGuid.value = ''
    }
    if (ok !== false) closePicker() // 原 fnAddPathToPlaylist 成功回调 closeModal()
  }

  // ---- 跨域钩子入口（player.js hooks.edit 契约 js:5053/435/480/548/720）----
  function isEditOpenFor(p) { return open.value && path.value === String(p || '') }
  function readEditFormTag() {
    const t = {}
    for (const n of ['title', 'artist', 'album', 'year', 'track', 'disc', 'lyrics']) t[n] = String(fields[n] || '')
    return t
  }
  function getCoverCandidate() { return editCoverFromCandidate.value }
  function closeEdit() { open.value = false; view.value = 'edit'; pickerFromCard.value = false }

  // 复制文件路径（原 editPathCopyBtn onclick js:4364）
  function copyPath() {
    const t = String(song.value.path || '')
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(t).then(() => setStatus('路径已复制')).catch(() => setStatus('复制失败'))
    } else {
      setStatus('当前环境不支持剪贴板')
    }
  }

  return {
    open, view, path, song, tag, sources, loading, lyricsLoadError,
    fields, editScrape, editChosen, editCoverFromCandidate, editDraft,
    coverBust, coverInputKey, coverUploading, saveBusy, saveHint, scrapeHint, canRepair, repairBusy,
    pickerLoading, pickerError, pickerPath, pickerName, pickerCreating, pickerAddingGuid, pickerPlaylists,
    coverPreviewUrl, coverImgSrc, lyricsLabel, lyricsPlaceholder, favActive, infoRows, deleteBusy,
    openEdit, saveDraft, fieldBaseline, resetField, uploadCover, saveEdit, repairFile,
    selectEditCandidate, applyCandidateFieldsToEdit, scrapeIntoEdit, playPreview,
    backToEdit, refreshAfterPlayerScrape, deleteSong, fnToggleFavorite,
    openPlaylistPicker, openPlaylistPickerFor, closePicker, pickerCreateAndAdd, pickerAddTo,
    isEditOpenFor, readEditFormTag, getCoverCandidate, closeEdit, copyPath,
  }
})