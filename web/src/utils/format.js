// 纯逻辑工具：歌词解析/偏移、时间/字节格式化（原 js() 移植，可单测）。

// parseLyricsForView(text)：解析歌词文本为 [{time,text}]（带时间戳）或 [{time:null,text}]（纯文本）。
// 跳过 [ti/ar/al/by/offset/re/ve/au/length/kana: 元数据行；[mm:ss.xx] 时间戳可多个。
export function parseLyricsForView(text) {
  const raw = String(text || '').replace(/\r/g, '').split('\n')
  const timed = []
  const plain = []
  const tre = /\[(\d{1,3}):(\d{2})(?:[.:](\d{1,3}))?\]/g
  for (const line0 of raw) {
    const line = line0.trim()
    if (!line) continue
    if (/^\[(ti|ar|al|by|offset|re|ve|au|length|kana):/i.test(line)) continue
    const times = []
    let m
    while ((m = tre.exec(line)) !== null) {
      let frac = 0
      if (m[3]) frac = parseInt(m[3], 10) / Math.pow(10, m[3].length)
      times.push(parseInt(m[1], 10) * 60 + parseInt(m[2], 10) + frac)
    }
    const content = line.replace(tre, '').trim()
    if (times.length) {
      for (const t of times) timed.push({ time: t, text: content })
    } else {
      plain.push({ text: line })
    }
  }
  if (timed.length) {
    timed.sort((a, b) => a.time - b.time)
    return timed
  }
  for (const p of plain) p.time = null
  return plain
}

// shiftLyricsTimestamps(text, offsetSec)：整体平移歌词时间戳（centisecond 精度，负值钳 0）。
export function shiftLyricsTimestamps(text, offsetSec) {
  const off = Number(offsetSec) || 0
  const src = String(text || '')
  if (!off || src.trim() === '') return src
  const raw = src.replace(/\r/g, '').split('\n')
  const tre = /\[(\d{1,3}):(\d{2})(?:[.:](\d{1,3}))?\]/g
  const out = []
  for (const line of raw) {
    if (/^\[offset:/i.test(line.trim())) continue
    out.push(line.replace(tre, (m, mm, ss, frac) => {
      const t = parseInt(mm, 10) * 60 + parseInt(ss, 10) + (frac ? parseInt(frac, 10) / Math.pow(10, frac.length) : 0)
      let cs = Math.round((t + off) * 100)
      if (cs < 0) cs = 0
      const minute = Math.floor(cs / 6000)
      const sec = Math.floor((cs % 6000) / 100)
      const frac2 = cs % 100
      return '[' + (minute < 10 ? '0' : '') + minute + ':' + (sec < 10 ? '0' : '') + sec + '.' + (frac2 < 10 ? '0' : '') + frac2 + ']'
    }))
  }
  return out.join('\n')
}

// fileTitleFromPath(path)：空歌名时用文件名（去掉目录与最后一个扩展名）作为歌名。
export function fileTitleFromPath(path) {
  const raw = String(path || '')
  if (!raw) return ''
  const base = raw.split(/[\\/]/).pop() || ''
  const idx = base.lastIndexOf('.')
  const stem = idx > 0 ? base.slice(0, idx) : base
  return stem.trim()
}

// fmtAudioTime(sec)：秒 → "mm:ss"（负数/非有限钳 0）。
export function fmtAudioTime(sec) {
  if (!isFinite(sec) || sec < 0) sec = 0
  const m = Math.floor(sec / 60)
  const s = Math.floor(sec % 60)
  return (m < 10 ? '0' : '') + m + ':' + (s < 10 ? '0' : '') + s
}

// fmtBytes(n)：字节 → 人类可读（B/KB/MB/GB）。
export function fmtBytes(n) {
  n = Number(n) || 0
  if (n >= 1024 * 1024 * 1024) return (n / 1024 / 1024 / 1024).toFixed(2) + ' GB'
  if (n >= 1024 * 1024) return (n / 1024 / 1024).toFixed(2) + ' MB'
  if (n >= 1024) return (n / 1024).toFixed(1) + ' KB'
  return n + ' B'
}

// fmtEditDate(ts)：unix 秒 → "YYYY-MM-DD HH:mm"。
export function fmtEditDate(ts) {
  const d = new Date(ts * 1000)
  const p = (n) => (n < 10 ? '0' : '') + n
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes())
}
