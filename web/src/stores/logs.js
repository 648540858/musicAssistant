// 运行日志 store（原 web.go currentLogType/openLogs/loadLogs js:6227-6247 移植）。
// 下载链接照抄原 window.location.href 语义（client.js base 前缀）。

import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, json, base } from '../api/client.js'

export const useLogsStore = defineStore('logs', () => {
  const currentLogType = ref('scan') // 原 currentLogType（'scan' | 'app'）
  const logOpen = ref(false)
  const logLines = ref([])
  const latestScan = ref('') // 响应 latestScan：最近一次扫描日志路径
  const logDir = ref('') // 响应 dir：日志目录
  const logPath = ref('') // 响应 path：当前日志文件
  const logLoading = ref(false)
  const downloadBusy = ref(false)
  const logError = ref('') // 原 loadLogs catch："日志加载失败: ..."

  // openLogs（照抄）：打开弹窗并加载；默认 'scan'（原 openLogs 末尾 loadLogs('scan')）
  function openLogs(type) {
    logOpen.value = true
    loadLogs(type || 'scan')
  }

  // loadLogs（照抄 js:6230）：GET /api/logs?type=&tail=500
  async function loadLogs(type) {
    if (logLoading.value) return
    currentLogType.value = type
    logLoading.value = true
    logError.value = ''
    try {
      const j = await json(await api('/api/logs?type=' + encodeURIComponent(type) + '&tail=500'))
      logDir.value = j.dir || ''
      logPath.value = j.path || ''
      latestScan.value = j.latestScan || ''
      logLines.value = Array.isArray(j.lines) ? j.lines : []
    } catch (e) {
      logError.value = '日志加载失败: ' + String((e && e.message) || e)
      logLines.value = []
    } finally {
      logLoading.value = false
    }
  }

  // 下载完整日志（照抄 js:6243：window.location.href = base + '/api/logs/download?type=' + type）
  function downloadLogs() {
    if (downloadBusy.value) return
    downloadBusy.value = true
    window.location.href = base + '/api/logs/download?type=' + encodeURIComponent(currentLogType.value)
    setTimeout(() => { downloadBusy.value = false }, 1500)
  }

  function close() {
    logOpen.value = false
  }

  return {
    currentLogType, logOpen, logLines, latestScan, logDir, logPath,
    logLoading, logError, downloadBusy,
    openLogs, loadLogs, downloadLogs, close,
  }
})