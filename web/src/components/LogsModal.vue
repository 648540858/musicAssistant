<script setup>
// 运行日志弹窗（原 web.go #logModal DOM js:2033-2038 + openLogs/loadLogs js:6228-6247 的组件化）。
// DOM 类名照抄：modal / modal-box / modal-head / modal-body / modal-actions / muted / logview（global.css）。
import { computed } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useLogsStore } from '../stores/logs.js'

const store = useLogsStore()

// 日志正文（照抄 loadLogs：lines.join('\n')，空 → '暂无日志'；失败 → '日志加载失败: ...'）
const logText = computed(() => {
  if (store.logError) return store.logError
  return store.logLines.length ? store.logLines.join('\n') : '暂无日志'
})

// 信息行（照抄：'日志目录: dir\n文件: path'；另显示 latestScan，契约含该字段）
const infoText = computed(() => {
  let t = '日志目录: ' + (store.logDir || '-') + '\n文件: ' + (store.logPath || '-')
  if (store.latestScan) t += '\n最近扫描日志: ' + store.latestScan
  return t
})
</script>

<template>
  <ModalShell :open="store.logOpen" title="运行日志" overlay-class="modal log-modal" @close="store.close()">
    <template #body>
      <div class="modal-actions" style="margin-top:0">
        <button :disabled="store.logLoading" :aria-busy="store.logLoading && store.currentLogType==='app'" @click="store.loadLogs('app')"><span v-if="store.logLoading && store.currentLogType==='app'" class="ma-spinner"></span> 应用日志</button>
        <button :disabled="store.logLoading" :aria-busy="store.logLoading && store.currentLogType==='scan'" @click="store.loadLogs('scan')"><span v-if="store.logLoading && store.currentLogType==='scan'" class="ma-spinner"></span> 扫描日志</button>
        <button :disabled="store.logLoading" :aria-busy="store.logLoading" @click="store.loadLogs(store.currentLogType)"><span v-if="store.logLoading" class="ma-spinner"></span> 刷新</button>
        <button :disabled="store.downloadBusy" :aria-busy="store.downloadBusy" @click="store.downloadLogs()"><span v-if="store.downloadBusy" class="ma-spinner"></span> {{ store.downloadBusy ? '下载中...' : '下载完整日志' }}</button>
      </div>
      <div class="muted" style="font-size:12px;margin:8px 0;word-break:break-all">{{ infoText }}</div>
      <div class="logview">
        <Loading v-if="store.logLoading" text="加载中..." />
        <template v-else>{{ logText }}</template>
      </div>
    </template>
  </ModalShell>
</template>