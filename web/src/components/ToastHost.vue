<script setup>
// Toast 宿主（原 #toast js:2101 移植）。
import { toastMsg, toastShow } from '../composables/useToast.js'
</script>

<template>
  <div id="toast" class="toast" :class="{ show: toastShow }">{{ toastMsg }}</div>
</template>
