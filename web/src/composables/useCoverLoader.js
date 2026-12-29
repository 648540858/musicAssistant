// 封面懒加载与并发限流。
// 问题：列表滚动经过大量卡片时，浏览器会为一瞬间进入视口的卡片同时排队数千个
// /api/cover 请求。HTTP/1.1 同源只有 6 条连接，慢封面请求（NAS/机械盘提取标签）
// 会把连接占满，分页请求 /api/songs 被长期排在后面，表现为“加载更多”一直转圈。
// 这里只对真正进入视口附近的卡片排队，并限制同时加载的封面数（留出连接给 API）。
const MAX_CONCURRENT_COVERS = 4
const COVER_TIMEOUT_MS = 15000

let activeCount = 0
const queue = []

function pump() {
  while (activeCount < MAX_CONCURRENT_COVERS && queue.length) {
    const job = queue.shift()
    if (job.cancelled || job.done) continue
    job.started = true
    activeCount++
    job.timer = setTimeout(() => {
      if (job.done) return
      job.release()
      if (job.fail) {
        try { job.fail(new Error('cover timeout')) } catch (e) {}
      }
    }, COVER_TIMEOUT_MS)
    try {
      job.start()
    } catch (e) {
      job.release()
      if (job.fail) {
        try { job.fail(e) } catch (e2) {}
      }
    }
  }
}

export function acquireCoverJob(start, fail) {
  const job = {
    start,
    fail,
    started: false,
    cancelled: false,
    done: false,
    timer: null,
  }
  job.release = () => {
    if (job.done) return
    job.done = true
    if (job.timer) {
      clearTimeout(job.timer)
      job.timer = null
    }
    if (job.started) {
      activeCount = Math.max(0, activeCount - 1)
      pump()
    } else {
      job.cancelled = true
    }
  }
  queue.push(job)
  pump()
  return job
}

let sharedObserver = null
const visibilityHandlers = new Map()

function getObserver() {
  if (sharedObserver || typeof IntersectionObserver === 'undefined') return sharedObserver
  sharedObserver = new IntersectionObserver((entries) => {
    for (const entry of entries) {
      const handler = visibilityHandlers.get(entry.target)
      if (handler) handler(entry.isIntersecting)
    }
  }, { rootMargin: '200px 0px' })
  return sharedObserver
}

// observeVisibility(el, cb): 持续观察元素是否在视口附近；返回停止观察函数。
export function observeVisibility(el, cb) {
  const obs = getObserver()
  if (!obs || !el) {
    cb(true)
    return () => {}
  }
  visibilityHandlers.set(el, cb)
  obs.observe(el)
  return () => {
    visibilityHandlers.delete(el)
    try { obs.unobserve(el) } catch (e) {}
  }
}
