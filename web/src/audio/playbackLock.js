// 跨页面播放接管（同源多标签页 / 多窗口 / iframe 互斥）。
// 策略：最后播放/恢复的页面接管，其余页面收到 claim 后自动暂停（不自动恢复）。
// 主通道 BroadcastChannel('ma-playback-v1')，不可用时回退 localStorage('ma_playback_claim_v1')。
// 消息格式：{ type: 'claim' | 'release', tabId, ts }
// 同一时刻的并发裁决：按 (ts, tabId) 字典序较大者胜出；本页每次 claim 的 ts 严格递增，
// 保证用户手动恢复/重新播放总能抢占当前页面。

const CHANNEL_NAME = 'ma-playback-v1'
const STORAGE_KEY = 'ma_playback_claim_v1'

function makeTabId() {
  try {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      return crypto.randomUUID()
    }
  } catch (e) { /* 回退到随机串 */ }
  return 'tab-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10)
}

function isNewer(a, b) {
  if (!a) return true
  if (!b) return false
  if (a.ts !== b.ts) return a.ts > b.ts
  return String(a.tabId || '') > String(b.tabId || '')
}

export function createPlaybackLock({ onTakenOver } = {}) {
  const tabId = makeTabId()
  const lastClaim = { ts: 0, tabId: '' }
  let bc = null
  let disposed = false

  function handleMessage(msg) {
    if (disposed || !msg || typeof msg !== 'object') return
    if (!msg.tabId || msg.tabId === tabId) return
    if (msg.type !== 'claim') return
    const incoming = { ts: Number(msg.ts) || 0, tabId: String(msg.tabId) }
    if (!isNewer(incoming, lastClaim)) return // 更旧的 claim 忽略
    lastClaim.ts = incoming.ts
    lastClaim.tabId = incoming.tabId
    try {
      if (typeof onTakenOver === 'function') onTakenOver(incoming)
    } catch (e) { /* 回调异常不影响通道 */ }
  }

  function onStorage(e) {
    if (e && e.key !== STORAGE_KEY) return
    if (!e || !e.newValue) return
    try {
      const msg = JSON.parse(e.newValue)
      // localStorage 回退：写入方可能不广播，统一走 handleMessage
      if (msg && msg.type === 'claim') handleMessage(msg)
    } catch (err) { /* 忽略损坏数据 */ }
  }

  if (typeof BroadcastChannel !== 'undefined') {
    try {
      bc = new BroadcastChannel(CHANNEL_NAME)
      bc.onmessage = (ev) => handleMessage(ev && ev.data)
    } catch (e) {
      bc = null
    }
  }
  if (!bc && typeof window !== 'undefined' && window.addEventListener) {
    window.addEventListener('storage', onStorage)
  }

  function broadcast(msg) {
    if (bc) {
      try { bc.postMessage(msg) } catch (e) { /* 通道已关闭等 */ }
      return
    }
    try {
      if (typeof window !== 'undefined' && window.localStorage) {
        window.localStorage.setItem(STORAGE_KEY, JSON.stringify(msg))
      }
    } catch (e) { /* 存储不可用 */ }
  }

  function claim() {
    if (disposed) return null
    const now = Date.now()
    // 严格递增：即使与已见到的远端 claim 同一毫秒，本地新 claim 也必须更新
    const ts = Math.max(now, lastClaim.ts + 1)
    lastClaim.ts = ts
    lastClaim.tabId = tabId
    const msg = { type: 'claim', tabId, ts }
    broadcast(msg)
    return msg
  }

  function release() {
    if (disposed) return
    broadcast({ type: 'release', tabId, ts: Date.now() })
  }

  function dispose() {
    if (disposed) return
    disposed = true
    if (bc) {
      try { bc.onmessage = null; bc.close() } catch (e) { /* noop */ }
      bc = null
    } else if (typeof window !== 'undefined' && window.removeEventListener) {
      window.removeEventListener('storage', onStorage)
    }
  }

  return { tabId, claim, release, dispose }
}
