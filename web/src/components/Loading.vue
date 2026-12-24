<script setup>
// 加载指示（原 loadingHtml/loadingInline js:2109-2110 移植）。
const props = defineProps({
  text: { type: String, default: '加载中...' },
  inline: { type: Boolean, default: false },
})
</script>

<template>
  <span v-if="inline" class="ma-loading-inline"><span class="ma-spinner"></span><span>{{ text }}</span></span>
  <div v-else class="ma-loading"><span class="ma-spinner"></span><span>{{ text }}</span></div>
</template>
