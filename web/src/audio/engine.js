// MAOP 流音频引擎（WebCodecs + Web Audio）：前端唯一播放路径，无回退。
//
// 流格式对应后端 internal/transcode 的 MAOP：
//   头部（8 字节）："MAOP" | version=1 | 声道数 | 每包时长 ms(20) | 保留
//   主体：重复 [uint32le 包长度][Opus 包负载]，每包恰好 20ms。
//
// 设计要点：
// - AudioDecoder(opus) 解码 48kHz PCM，AudioBufferSourceNode 链式调度输出；
// - 播放时钟 = AudioContext.currentTime；暂停/恢复用 ctx.suspend()/resume()，
//   挂起期间 currentTime 冻结，位置计算无需任何修正；
// - seek = 中断当前流并按 start 参数重新请求（后端按时间定位），
//   与文件大小/Content-Length 完全无关，只依赖已入库的曲目时长；
// - 浏览器缺少 WebCodecs Opus 解码能力时直接报错（不做 <audio> 回退）。

const MAOP_MAGIC = 'MAOP'
const MAOP_HEADER_SIZE = 8
const START_LATENCY = 0.12 // 首包延迟调度秒数（留给调度抖动的小缓冲）
const SEEK_START_LATENCY = 0.06 // seek 起播更贴近当前时钟，减少可感知延迟
// 起播预缓冲：首个流在解码出这么长的音频后才开始调度出声，避免刚打开/刚 seek
// 时因网络/转码首包抖动导致的开头卡顿（缓存文件数据瞬间到达，无额外延迟）。
const START_BUFFER_SEC = 1.0
// seek/起播预缓冲：普通打开保留 1s 消除转码首包抖动；seek 时用户已等待，只缓冲
// 一小段（约 12 包）即起播，避免每次都额外多等 1 秒才出声。
const SEEK_START_BUFFER_SEC = 0.24
// 背压阈值：已调度未播完的缓冲区数量上限（20ms/包）。超过则暂停喂包，
// 防止缓存文件秒级送达时解码器无限制缓冲整首曲目（长曲目可达 GB 级内存）。
const QUEUE_HIGH_WATER = 240 // ≈4.8s 音频
// 解码在途包数上限：WebCodecs 的 decode() 同步增加 decodeQueueSize，而输出回调在之后的
// 宏任务里才递增 _queued；只按 _queued 背压时，包循环会在微任务链里连续喂完整个已到达的流
// 绕过背压（缓存文件秒级送达时整首一次性解码并调度数千 BufferSource，导致卡顿/爆内存）。
const DECODE_QUEUE_HIGH_WATER = 32 // ≈0.64s 音频

// AudioData → AudioBuffer。必须区分 WebCodecs 的输出布局：
// - 'f32'：交错（interleaved），只有 planeIndex 0，长度 = frames * channels；
// - 'f32-planar'：平面，每个声道一个 plane（planeIndex 0..channels-1）。
// Chrome 的 Opus AudioDecoder 输出是交错 'f32'（用 planeIndex>=1 调 allocationSize/copyTo
// 会抛 Invalid planeIndex）；部分浏览器输出 'f32-planar'，两条路径都要支持。
function audioDataToBuffer(audioCtx, audioData) {
  const nCh = audioData.numberOfChannels
  const nFrames = audioData.numberOfFrames
  const format = audioData.format
  if (format !== 'f32' && format !== 'f32-planar') {
    throw new Error('不支持的解码输出格式: ' + String(format))
  }
  const buf = audioCtx.createBuffer(nCh, nFrames, audioData.sampleRate)
  if (format === 'f32' && nCh > 1) {
    // 交错：单 plane 拷贝后解交错到各声道。
    const tmp = new Float32Array(nFrames * nCh)
    audioData.copyTo(tmp, { planeIndex: 0, frameOffset: 0, frameCount: nFrames })
    for (let c = 0; c < nCh; c++) {
      const plane = new Float32Array(nFrames)
      for (let i = 0; i < nFrames; i++) plane[i] = tmp[i * nCh + c]
      buf.copyToChannel(plane, c)
    }
  } else {
    // 单声道（'f32' 也只有一个平面）或平面格式：逐声道拷贝。
    for (let c = 0; c < nCh; c++) {
      const plane = new Float32Array(nFrames)
      audioData.copyTo(plane, { planeIndex: format === 'f32' ? 0 : c, frameOffset: 0, frameCount: nFrames })
      buf.copyToChannel(plane, c)
    }
  }
  return buf
}

// 增量读缓冲：pos..len 为未消费区，fill 追加网络块，EOF 且数据不足时返回 false。
class StreamBuf {
  constructor() { this.data = new Uint8Array(256 * 1024); this.len = 0; this.pos = 0 }
  async fill(reader, need) {
    while (this.len - this.pos < need) {
      const { done, value } = await reader.read()
      if (done) return false
      const end = this.len + value.length
      if (end > this.data.length) {
        const grown = new Uint8Array(Math.max(this.data.length * 2, end))
        const keep = this.len - this.pos
        grown.set(this.data.subarray(this.pos, this.len), 0)
        this.data = grown
        this.pos = 0
        this.len = keep
      }
      this.data.set(value, this.len)
      this.len += value.length
    }
    return true
  }
  consume(n) { this.pos += n }
}

// 同一文档内可能存在的引擎实例（重复初始化/多 iframe 场景兜底互斥）：
// 任意引擎开始播放或恢复时先暂停其他引擎，保证同一文档只有一个引擎出声。
const liveEngines = new Set()

// Opus 支持检测结果缓存（Promise）：首次检测后同文档内复用，浏览器刷新后重新检测。
let _opusSupportCheck = null

export class MaopEngine {
  constructor() {
    liveEngines.add(this)
    // 回调（由 player store 注入）
    this.onReady = null // 首段音频已调度（加载完成，可开始出声）
    this.onError = null // (msg: string) => void
    this._ctx = null
    this._gain = null
    this._volume = 1
    this._gen = 0 // 流世代号：所有异步路径持 gen 快照，不符即视为已取消
    this._ctrl = null
    this._reader = null
    this._decoder = null
    this._sources = [] // 已调度未播完的源（onended 自动移除；取消时全部 stop）
    this._queued = 0 // 已调度未播完缓冲区计数（背压依据）
    this._pending = [] // 起播前预缓冲的 AudioBuffer（尚未调度出声）
    this._pendingSec = 0 // 预缓冲总时长（秒）
    this._waiters = [] // 背压等待队列（_queued 降到高水位以下时唤醒）
    this._nextCtx = 0 // 下一个缓冲区的调度起点（AudioContext 时间）
    this._anchorCtx = 0 // 音频锚点：anchorStream 秒在 anchorCtx 时刻出声
    this._anchorStream = 0
    this._hasAudio = false
    this._streamDone = false
    this._startOffset = 0 // 当前流的起点（歌曲秒）
    this._seekMode = false // 本次开流是否带起点（seek）
    this._playing = false
    this._lastError = ''
  }

  get playing() { return this._playing }

  static get supported() {
    return typeof window !== 'undefined' && typeof AudioDecoder !== 'undefined'
      && typeof AudioContext !== 'undefined' && typeof EncodedAudioChunk !== 'undefined'
  }

  // 真实能力检测：不仅检查 WebCodecs 对象存在，还向浏览器确认 opus 解码配置
  // 是否真正受支持（部分环境有 AudioDecoder 但不支持 opus）。结果缓存在模块级，
  // 同一文档内多次播放不重复检测；检测异常按“不支持”处理。
  static async checkOpusSupport() {
    if (_opusSupportCheck) return await _opusSupportCheck
    _opusSupportCheck = (async () => {
      if (!MaopEngine.supported) return false
      try {
        const r = await AudioDecoder.isConfigSupported({ codec: 'opus', sampleRate: 48000, numberOfChannels: 1 })
        return !!(r && r.supported === true)
      } catch (e) {
        return false // 检测本身失败：按不支持处理，避免底层解码器报错刷屏
      }
    })()
    return await _opusSupportCheck
  }

  // 歌曲位置（秒）。未出声时 = 流起点；出声后按时钟连续推进；
  // 暂停期间 AudioContext 挂起、currentTime 冻结，位置自然静止。
  position() {
    if (!this._ctx || !this._hasAudio) return this._startOffset
    return this._anchorStream + Math.max(0, this._ctx.currentTime - this._anchorCtx)
  }

  // 流已播完（EOF + 全部缓冲已调度且时钟已越过末尾）。
  finished() {
    return this._streamDone && this._hasAudio && this._ctx
      && this._ctx.currentTime >= this._nextCtx - 0.05
  }

  // 打开/seek 到 startSec 秒并播放。重复调用 = 中断旧流重新开流（seek 语义）。
  async start(url, startSec) {
    if (!MaopEngine.supported) {
      this._fail('当前浏览器不支持 WebCodecs 音频解码（需 Chrome 94+ / Safari 16.4+ / 新版 Firefox）')
      return
    }
    liveEngines.add(this)
    this._pauseOthers()
    const gen = ++this._gen
    this._teardown()
    this._startOffset = Math.max(0, Number(startSec) || 0)
    this._seekMode = this._startOffset > 0
    this._hasAudio = false
    this._streamDone = false
    this._nextCtx = 0
    this._playing = true
    this._lastError = ''
    try {
      await this._ensureCtx()
    } catch (e) {
      if (this._gen !== gen) return
      this._playing = false
      this._fail('无法启动音频上下文: ' + ((e && e.message) || e))
      return
    }
    if (this._gen !== gen) return
    if (!this._playing && this._ctx) { // 异步建 ctx 期间被 pause（如暂停中 seek）：按意图挂起
      try { this._ctx.suspend() } catch (e) { /* noop */ }
    }
    this._runStream(url, gen, this._startOffset).catch((e) => {
      if (this._gen !== gen) return // 取消属正常路径
      const name = (e && e.name) || ''
      if (name === 'AbortError') return
      this._fail('音频流中断: ' + ((e && e.message) || e))
    })
  }

  pause() {
    // 意图位无条件生效：ctx 可能尚未创建（seek 暂停分支在 start 异步完成前调用），
    // 此时只置位；_ensureCtx 完成后 start() 会按意图挂起。
    this._playing = false
    this.suspend()
  }

  // 静音但保留 AudioContext（关闭播放器时挂起输出，下次播放直接恢复，避免手势策略拦截）。
  suspend() {
    if (this._ctx && this._ctx.state === 'running') {
      try { this._ctx.suspend() } catch (e) { /* 挂起失败不影响语义 */ }
    }
  }

  resume() {
    liveEngines.add(this)
    this._pauseOthers()
    this._playing = true
    if (this._ctx && this._ctx.state !== 'closed') {
      try {
        const p = this._ctx.resume()
        if (p && p.catch) p.catch(() => { /* 自动播放策略拒绝时由调用方处理 */ })
      } catch (e) { /* noop */ }
    }
  }

  setVolume(v) {
    this._volume = Math.max(0, Math.min(1, Number(v) || 0))
    if (this._gain) this._gain.gain.value = this._volume
  }

  // 完全停止（关闭播放器）：中断流并释放解码器/调度源。
  // 不主动挂起 AudioContext（避免与紧随其后的 start() 产生 suspend/resume 竞态）；
  // 静音由 stop 后调用 pause()/suspend() 或页面离开时的 destroy() 保证。
  stop() {
    this._gen++
    this._teardown()
    this._playing = false
    this._hasAudio = false
    this._streamDone = false
    this._startOffset = 0
    this._nextCtx = 0
  }

  // 彻底销毁（页面离开/bfcache 前）：停止全部源并关闭 AudioContext 释放音频设备。
  // 可重复调用；之后再次 start() 会由 _ensureCtx 重建上下文。
  destroy() {
    this._gen++
    this._teardown()
    this._playing = false
    this._hasAudio = false
    this._streamDone = false
    this._startOffset = 0
    this._nextCtx = 0
    liveEngines.delete(this)
    const ctx = this._ctx
    this._ctx = null
    this._gain = null
    if (ctx) {
      try {
        const p = ctx.close()
        if (p && p.catch) p.catch(() => { /* 已关闭 */ })
      } catch (e) { /* noop */ }
    }
  }

  // ---- 内部 ----

  _pauseOthers() {
    for (const other of liveEngines) {
      if (other !== this) {
        try { other.pause() } catch (e) { /* noop */ }
      }
    }
  }

  async _ensureCtx() {
    if (!this._ctx || this._ctx.state === 'closed') {
      this._ctx = new AudioContext({ latencyHint: 'interactive' })
      this._gain = this._ctx.createGain()
      this._gain.gain.value = this._volume
      this._gain.connect(this._ctx.destination)
    }
    if (this._ctx.state === 'suspended') {
      await this._ctx.resume() // 需在用户手势内调用；被拒绝时抛错
    }
  }

  _teardown() {
    if (this._ctrl) { try { this._ctrl.abort() } catch (e) { /* noop */ } this._ctrl = null }
    if (this._reader) {
      // cancel() 返回 Promise（非同步抛出）：abort 已把响应流置错，此时 cancel()
      // 的 Promise 会以 AbortError 拒绝。try/catch 拦不住异步拒绝，必须挂 catch，
      // 否则每次 stop/seek/切歌都产生 Uncaught (in promise) AbortError。
      const reader = this._reader
      this._reader = null
      try { reader.cancel().catch(() => { /* 流已被中断，取消失败属正常路径 */ }) } catch (e) { /* noop */ }
    }
    if (this._decoder) { try { this._decoder.close() } catch (e) { /* noop */ } this._decoder = null }
    const srcs = this._sources.slice()
    this._sources = []
    this._queued = 0
    this._pending = []
    this._pendingSec = 0
    for (const w of this._waiters.splice(0)) w() // 唤醒背压等待者：其循环内 gen 检查会退出
    for (const s of srcs) { try { s.stop() } catch (e) { /* 未出声的源被取消 */ } }
  }

  async _runStream(url, gen, startSec) {
    const ctrl = new AbortController()
    this._ctrl = ctrl
    const res = await fetch(url, { signal: ctrl.signal })
    if (this._gen !== gen) return
    if (!res.ok) {
      let msg = 'HTTP ' + res.status
      try { const t = await res.text(); if (t.trim()) msg = t.trim() } catch (e) { /* noop */ }
      this._fail(msg)
      return
    }
    if (!res.body) { this._fail('音频流不可读（响应无 body）'); return }
    const reader = res.body.getReader()
    this._reader = reader
    const sb = new StreamBuf()

    // ---- 头部 ----
    if (!(await sb.fill(reader, MAOP_HEADER_SIZE))) { this._fail('音频流头部不完整'); return }
    const hdr = sb.data
    if (String.fromCharCode(hdr[0], hdr[1], hdr[2], hdr[3]) !== MAOP_MAGIC || hdr[4] !== 1) {
      this._fail('音频流格式无效（非 MAOP v1）'); return
    }
    const channels = hdr[5]
    const packetMs = hdr[6]
    if (channels < 1 || channels > 2 || packetMs !== 20) {
      this._fail('音频流参数无效: channels=' + channels + ' packetMs=' + packetMs); return
    }
    console.log('[AudioEngine] MAOP 头部解析成功: channels=' + channels + ' packetMs=' + packetMs)
    sb.consume(MAOP_HEADER_SIZE)

    // ---- 解码器 ----
    let decoder
    try {
      decoder = new AudioDecoder({
        output: (ad) => this._onAudioData(ad, gen),
        error: (e) => {
          if (this._gen !== gen) return
          console.error('[AudioEngine] Opus 解码失败:', (e && e.message) || e)
          this._fail('Opus 解码失败: ' + ((e && e.message) || e))
        },
      })
      decoder.configure({ codec: 'opus', sampleRate: 48000, numberOfChannels: channels })
    } catch (e) {
      this._fail('Opus 解码器不可用: ' + ((e && e.message) || e))
      return
    }
    console.log('[AudioEngine] Opus 解码器已创建')
    this._decoder = decoder

    // ---- 包循环（带背压：队列满时等待播放追上来再喂包）----
    let idx = 0
    for (;;) {
      while (this._queued + this._pending.length >= QUEUE_HIGH_WATER
        || decoder.decodeQueueSize >= DECODE_QUEUE_HIGH_WATER) {
        if (this._gen !== gen) return
        await this._waitQueueSlot()
      }
      if (!(await sb.fill(reader, 4))) {
        if (sb.len === sb.pos) break // 干净 EOF
        this._fail('音频流在包长度处截断'); return
      }
      const plen = (sb.data[sb.pos] | (sb.data[sb.pos + 1] << 8) | (sb.data[sb.pos + 2] << 16) | (sb.data[sb.pos + 3] << 24)) >>> 0
      if (plen === 0 || plen > 4 * 1024 * 1024) { this._fail('音频流包长度异常: ' + plen); return }
      // 注意：sb.pos 仍指向 4 字节包长前缀，需要 4+plen 字节才完整；
      // 且 fill 可能触发缓冲重整（pos 归零），afterLen 必须在 fill 之后计算。
      if (!(await sb.fill(reader, 4 + plen))) { this._fail('音频流在包体处截断'); return }
      const afterLen = sb.pos + 4
      const packet = sb.data.slice(afterLen, afterLen + plen)
      sb.consume(4 + plen)
      const chunk = new EncodedAudioChunk({
        type: idx === 0 ? 'key' : 'delta',
        timestamp: Math.round(idx * packetMs * 1000),
        data: packet,
      })
      if (decoder.state !== 'configured') return // 解码器已因错误关闭：停止喂包
      try {
        decoder.decode(chunk)
      } catch (e) {
        if (this._gen !== gen) return
        this._fail('Opus 解码失败: ' + ((e && e.message) || e))
        return
      }
      idx++
      if (this._gen !== gen) return // 流被取消：剩余包不再喂入
    }
    // EOF：flush 解码器取出尾部样本
    try { await decoder.flush() } catch (e) { /* flush 失败时已调度音频仍可播完 */ }
    if (this._gen !== gen) return
    this._streamDone = true
    // 短曲或预缓冲未满就 EOF：把已解码的音频调度出声。
    if (!this._hasAudio && this._pending.length) this._startPending()
  }

  _waitQueueSlot() {
    return new Promise((resolve) => { this._waiters.push(resolve) })
  }

  // 任何背压状态变化（输出回调、onended、teardown）都唤醒等待的包循环，
  // 由循环自己按复合条件重新判断是否继续等待。
  _notifyQueue() {
    for (const w of this._waiters.splice(0)) w()
  }

  // 把预缓冲的 AudioBuffer 按时间顺序调度到当前时钟 + START_LATENCY 起播，
  // 并建立播放锚点（位置计算依赖 anchorCtx / anchorStream）。
  _startPending() {
    if (this._hasAudio || !this._pending.length) return
    let startCtx = this._ctx.currentTime + (this._seekMode ? SEEK_START_LATENCY : START_LATENCY)
    this._hasAudio = true
    this._anchorCtx = startCtx
    this._anchorStream = this._startOffset
    const pending = this._pending
    this._pending = []
    this._pendingSec = 0
    for (const buf of pending) startCtx = this._scheduleBuffer(buf, startCtx)
    // 预缓冲整段调度完成后，必须把调度游标推进到其末尾；否则后续解码帧会按
    // currentTime（早于预缓冲起播点 0.12s 且落在预缓冲区间内）另行调度，与预缓冲
    // 重叠播放（seek 后先听到后面的声音再跳回起点），这是 seek 回退的根因。
    this._nextCtx = startCtx
    if (this.onReady) this.onReady()
  }

  _scheduleBuffer(buf, startCtx) {
    const src = this._ctx.createBufferSource()
    src.buffer = buf
    src.connect(this._gain)
    src.start(startCtx)
    this._sources.push(src)
    this._queued++
    src.onended = () => {
      const i = this._sources.indexOf(src)
      if (i < 0) return // teardown 已清理（旧流被取消），不递减计数
      this._sources.splice(i, 1)
      this._queued--
      this._notifyQueue()
    }
    return startCtx + buf.duration
  }

  _onAudioData(ad, gen) {
    if (this._gen !== gen) { try { ad.close() } catch (e) { /* noop */ } return }
    let buf
    try { buf = audioDataToBuffer(this._ctx, ad) } catch (e) {
      try { ad.close() } catch (e2) { /* noop */ }
      this._fail((e && e.message) || String(e))
      return
    }
    ad.close()
    if (!this._hasAudio) {
      // 起播前先预缓冲，攒够阈值再开始出声（seek 使用更小的阈值）。
      this._pending.push(buf)
      this._pendingSec += buf.duration
      const need = this._seekMode ? SEEK_START_BUFFER_SEC : START_BUFFER_SEC
      if (this._pendingSec >= need || this._streamDone) this._startPending()
      this._notifyQueue()
      return
    }
    const startCtx = Math.max(this._nextCtx, this._ctx.currentTime)
    this._nextCtx = this._scheduleBuffer(buf, startCtx)
    this._notifyQueue()
  }

  _fail(msg) {
    console.error('[AudioEngine] 播放失败:', msg)
    this._lastError = msg
    this._playing = false
    if (this.onError) this.onError(msg)
  }
}
