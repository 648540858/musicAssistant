// 原生 <audio> 回退引擎（非安全环境 / 浏览器无 WebCodecs Opus 时使用）。
// 与 MaopEngine 暴露相同播放接口，store 可无感切换：
//   onReady / onError(msg, kind) / playing / position() / finished() /
//   start(url, startSec, opts) / pause() / suspend() / resume() / setVolume(v) /
//   stop() / destroy() / seek(t)
// 两种取流方式：
//   - 原始文件直出（opts.stream=false，/api/audioNative，支持 Range）：position() = currentTime（歌曲绝对时间），seek 直接设 currentTime；
//   - 转码流（opts.stream=true，/api/audio?fmt=mp3，不可 seek）：position() = startSec + currentTime，seek 由调用方重建带 start 的 URL。
export class NativeAudioEngine {
  constructor() {
    this.onReady = null
    this.onError = null
    this._audio = null
    this._playing = false
    this._ended = false
    this._stream = false // true=转码流（currentTime 相对流起点）；false=可 seek 的原始文件
    this._startOffset = 0 // seek 起点（秒，歌曲绝对时间）
    this._gen = 0
    this._readyFired = false
    this._volume = 1
    this._lastError = ''
  }

  get playing() { return this._playing }

  finished() { return this._ended }

  position() {
    const a = this._audio
    if (!a) return this._startOffset
    const t = a.currentTime
    if (!isFinite(t)) return this._startOffset
    return this._stream ? (this._startOffset + t) : t
  }

  _ensureAudio() {
    if (this._audio) return this._audio
    const a = new Audio()
    a.preload = 'auto'
    try { a.volume = this._volume } catch (e) { /* noop */ }
    a.addEventListener('canplay', () => { this._fireReady() })
    a.addEventListener('loadeddata', () => { this._fireReady() })
    a.addEventListener('loadedmetadata', () => { this._applyStartOffset() })
    a.addEventListener('playing', () => {
      this._playing = true
      this._fireReady()
    })
    a.addEventListener('ended', () => {
      this._ended = true
      this._playing = false
    })
    a.addEventListener('error', () => { this._onMediaError() })
    this._audio = a
    return a
  }

  // 原始文件直出且带起点（断线恢复/暂停后重开）：元数据就绪后跳到歌曲绝对时间。
  _applyStartOffset() {
    const a = this._audio
    if (!a || this._stream) return
    if (this._startOffset > 0 && Math.abs(a.currentTime - this._startOffset) > 0.05) {
      try { a.currentTime = this._startOffset } catch (e) { /* noop */ }
    }
  }

  _fireReady() {
    if (this._readyFired) return
    this._readyFired = true
    if (this.onReady) { try { this.onReady() } catch (e) { /* noop */ } }
  }

  _fail(msg, kind) {
    this._playing = false
    this._lastError = String(msg || '播放失败')
    if (this.onError) { try { this.onError(this._lastError, kind || 'other') } catch (e) { /* noop */ } }
  }

  _onMediaError() {
    const a = this._audio
    const err = a && a.error
    const code = err ? err.code : 0
    if (code === 1) return // MEDIA_ERR_ABORTED：主动切换/停止，忽略
    if (code === 2) { this._fail('音频连接中断', 'network'); return }
    if (code === 3) { this._fail('音频解码失败', 'unsupported'); return }
    if (code === 4) { this._fail('音频格式不受支持或加载失败', 'unsupported'); return }
    this._fail('音频播放失败' + (err && err.message ? (': ' + err.message) : ''), 'other')
  }

  _detach() {
    const a = this._audio
    if (!a) return
    try { a.pause() } catch (e) { /* noop */ }
    try { a.removeAttribute('src') } catch (e) { /* noop */ }
    try { a.load() } catch (e) { /* noop */ }
  }

  // opts.stream: true=转码流（不可 seek）；默认按 URL 判断（/api/audio? → 转码流）。
  async start(url, startSec, opts) {
    const a = this._ensureAudio()
    const gen = ++this._gen
    this._startOffset = Math.max(0, Number(startSec) || 0)
    this._stream = (opts && opts.stream !== undefined) ? !!opts.stream : (String(url).indexOf('/api/audio?') >= 0)
    this._readyFired = false
    this._ended = false
    this._playing = true
    this._lastError = ''
    this._detach()
    a.src = url
    try { a.load() } catch (e) { /* noop */ }
    if (!this._stream) {
      // 原始文件：loadedmetadata 前尝试定位（部分浏览器允许预置 currentTime）
      if (this._startOffset > 0) {
        try { a.currentTime = this._startOffset } catch (e) { /* noop */ }
      }
    }
    try {
      await a.play()
    } catch (e) {
      if (gen !== this._gen) return
      if (e && e.name === 'AbortError') return
      if (e && e.name === 'NotAllowedError') {
        this._playing = false
        this._fail('浏览器阻止了自动播放，请点击播放按钮重试', 'other')
        return
      }
      // play() 拒绝时媒体错误事件通常已触发；未触发时兜底上报
      if (!a.error) this._fail('无法播放: ' + ((e && e.message) || e), 'other')
      return
    }
    if (gen !== this._gen || !this._playing) { try { a.pause() } catch (e) { /* noop */ } }
  }

  pause() {
    this._playing = false
    if (this._audio) { try { this._audio.pause() } catch (e) { /* noop */ } }
  }

  // 与 pause 等价：原生引擎无 Web Audio 输出设备需要挂起。
  suspend() { this.pause() }

  resume() {
    const a = this._audio
    if (!a || !a.getAttribute('src')) return
    this._playing = true
    this._ended = false
    const p = a.play()
    if (p && p.catch) {
      p.catch((e) => {
        if (e && e.name === 'AbortError') return
        this._playing = false
        if (!a.error) this._fail('无法恢复播放: ' + ((e && e.message) || e), 'other')
      })
    }
  }

  // 原始文件直出：直接定位（不重建请求）。转码流返回 false，由调用方重建带 start 的 URL。
  seek(t) {
    if (this._stream) return false
    const a = this._audio
    if (!a) return false
    try { a.currentTime = Math.max(0, Number(t) || 0); return true } catch (e) { return false }
  }

  setVolume(v) {
    const x = Number(v)
    if (isFinite(x)) this._volume = Math.max(0, Math.min(1, x))
    if (this._audio) { try { this._audio.volume = this._volume } catch (e) { /* noop */ } }
  }

  stop() {
    this._gen++
    this._playing = false
    this._ended = false
    this._readyFired = false
    this._startOffset = 0
    this._stream = false
    this._detach()
  }

  destroy() {
    this._gen++
    this._playing = false
    this._ended = false
    this._readyFired = false
    const a = this._audio
    if (a) {
      try { a.pause() } catch (e) { /* noop */ }
      try { a.removeAttribute('src') } catch (e) { /* noop */ }
      try { a.load() } catch (e) { /* noop */ }
    }
    this._audio = null
  }
}
