<script setup>
// 确认/提示对话框宿主（原 #appDialogModal js:2268-2330 移植）。
// z-index 600（高于普通弹窗）；ESC 关闭（false），Enter 确认（焦点在按钮时除外）。
import { ref, watch, onMounted, onBeforeUnmount } from 'vue'
import { dialogState, closeDialog, closeDialogExtra } from '../composables/useDialog.js'

const okRef = ref(null)
const checked = ref(false)

watch(() => dialogState.open, (v) => {
  if (v) {
    checked.value = !!(dialogState.checkbox && dialogState.checkbox.checked)
    if (okRef.value) { try { okRef.value.focus() } catch (e) { /* noop */ } }
  }
})

function onKey(ev) {
  if (!dialogState.open) return
  if (ev.key === 'Escape') { ev.preventDefault(); closeDialog(false) }
  else if (ev.key === 'Enter' && (!ev.target || ev.target.tagName !== 'BUTTON')) { ev.preventDefault(); closeDialog(true) }
}

// 关闭前把 checkbox 勾选状态写回 dialogState（供 appDialogChecked() 读取，原 appDialogChecked 语义）
function syncChecked() {
  if (dialogState.checkbox) dialogState.checkbox.checked = checked.value
}
function onOk() { syncChecked(); closeDialog(true) }
function onCancel() { syncChecked(); closeDialog(false) }
function onClose() { syncChecked(); closeDialog(false) }

onMounted(() => document.addEventListener('keydown', onKey))
onBeforeUnmount(() => document.removeEventListener('keydown', onKey))
</script>

<template>
  <Teleport to="body">
    <div id="appDialogModal" class="modal app-dialog-modal" :class="{ hidden: !dialogState.open }" style="z-index:600">
      <div class="modal-box app-dialog-box">
        <div class="modal-head">
          <span>{{ dialogState.title }}</span>
          <button v-if="dialogState.mode !== 'alert'" class="modal-close-x" title="关闭" aria-label="关闭" @click="onClose"><i class="iconfont ri-close-line"></i></button>
        </div>
        <div class="modal-body">
          <div class="app-dialog-message">{{ dialogState.message }}</div>
          <div v-if="dialogState.checkbox" class="app-dialog-checkrow">
            <input type="checkbox" v-model="checked"><span>{{ dialogState.checkbox.label }}</span>
          </div>
          <div class="modal-actions app-dialog-actions">
            <button v-if="dialogState.extraText" class="app-dialog-extra" :class="dialogState.extraDanger ? 'danger' : 'primary'" @click="closeDialogExtra()">{{ dialogState.extraText }}</button>
            <button v-if="dialogState.mode !== 'alert'" @click="onCancel">{{ dialogState.cancelText }}</button>
            <button ref="okRef" :class="dialogState.danger ? 'danger' : 'primary'" @click="onOk">{{ dialogState.okText }}</button>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
