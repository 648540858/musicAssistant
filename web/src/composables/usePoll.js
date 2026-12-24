// 统一轮询（原 9 处轮询的公共抽象）：reqSeq 防陈旧响应 + 失败重试计数 + done 自动停止。
// fetchFn(mySeq) 返回 Promise<{done, data, error?, ...}>；响应携带旧 seq 时被丢弃。
import { ref } from 'vue'

export function usePoll(opts = {}) {
  const interval = opts.interval || 1000
  const maxRetries = opts.maxRetries || 3
  const running = ref(false)
  const seq = ref(0)
  let timer = null

  function stop() {
    clearTimeout(timer)
    timer = null
    seq.value++ // 使在途响应失效
    running.value = false
  }

  // start(fetchFn, { onResult, onDone, onFail })
  function start(fetchFn, handlers = {}) {
    stop()
    running.value = true
    const mySeq = ++seq.value
    let retries = 0
    const tick = async () => {
      let res
      try {
        res = await fetchFn(mySeq)
      } catch (e) {
        res = { error: String(e) }
      }
      if (mySeq !== seq.value) return // 陈旧响应：已 stop 或新一轮 start
      if (res.error) {
        retries++
        if (handlers.onFail) handlers.onFail(res.error)
        if (retries >= maxRetries) {
          running.value = false
          if (handlers.onDone) handlers.onDone(res)
          return
        }
        timer = setTimeout(tick, interval * 2)
        return
      }
      retries = 0
      if (handlers.onResult) handlers.onResult(res)
      if (res.done) {
        running.value = false
        if (handlers.onDone) handlers.onDone(res)
        return
      }
      timer = setTimeout(tick, interval)
    }
    tick()
  }

  return { start, stop, running, seq }
}
