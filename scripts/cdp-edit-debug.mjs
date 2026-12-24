// 一次性调试：捕获 EditModal 渲染错误的完整堆栈
const BASE = process.argv[2] || 'http://127.0.0.1:5174/'
const DEBUG_PORT = 9222
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function connect(wsUrl) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(wsUrl)
    let id = 0
    const pending = new Map()
    ws.addEventListener('open', () => {
      const send = (method, params = {}) => new Promise((resolve, reject) => {
        const msg = { id: ++id, method, params }
        pending.set(msg.id, { resolve, reject })
        ws.send(JSON.stringify(msg))
      })
      ws.addEventListener('message', (ev) => {
        const m = JSON.parse(ev.data)
        if (m.id && pending.has(m.id)) {
          const p = pending.get(m.id)
          pending.delete(m.id)
          if (m.error) p.reject(new Error(JSON.stringify(m.error)))
          else p.resolve(m.result)
        }
      })
      resolve(send)
    })
    ws.addEventListener('error', reject)
  })
}

const main = async () => {
  const targets = await (await fetch(`http://127.0.0.1:${DEBUG_PORT}/json/list`)).json()
  const page = targets.find((t) => t.type === 'page')
  const send = await connect(page.webSocketDebuggerUrl)
  await send('Runtime.enable')
  await send('Page.navigate', { url: BASE })
  await sleep(2500)
  // 安装错误捕获（Error 完整序列化）
  await send('Runtime.evaluate', { expression: `
    window.__errs = [];
    const ser = (x) => (x instanceof Error ? (x.stack || String(x)) : typeof x === 'object' ? JSON.stringify(x) : String(x));
    const ow = console.warn, oe = console.error;
    console.warn = (...a) => { window.__errs.push('WARN ' + a.map(ser).join(' | ')); ow(...a); };
    console.error = (...a) => { window.__errs.push('ERR ' + a.map(ser).join(' | ')); oe(...a); };
    window.addEventListener('error', (e) => { window.__errs.push('UNCAUGHT ' + (e.error && e.error.stack ? e.error.stack : e.message)); });
    window.addEventListener('unhandledrejection', (e) => { window.__errs.push('REJECTION ' + (e.reason && e.reason.stack ? e.reason.stack : String(e.reason))); });
    'hooked'
  ` })
  await send('Runtime.evaluate', { expression: `(() => { const b = document.querySelector('.card .edit-btn'); if (b) b.click(); return b ? 'clicked' : 'no-btn'; })()` })
  await sleep(2000)
  const r = await send('Runtime.evaluate', { expression: "window.__errs.length ? window.__errs.join(' ||| ') : '(no errors captured)'" })
  console.log(r.result && r.result.result ? String(r.result.result.value) : JSON.stringify(r))
  process.exit(0)
}
main().catch((e) => { console.error('FATAL', e); process.exit(1) })
