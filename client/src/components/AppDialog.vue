<script setup>
import { onMounted, ref } from 'vue'
import { X } from '@lucide/vue'

defineProps({ title: { type: String, required: true }, wide: Boolean })
const emit = defineEmits(['close'])
const dialog = ref(null)

// 原生模态框负责焦点约束、Escape 和恢复焦点。只有遮罩本身被点击才关闭，
// 以免表单输入或选中报告文本时误关窗口。
onMounted(() => dialog.value.showModal())
</script>

<template>
  <dialog
    ref="dialog" class="app-dialog" :class="{ 'wide-dialog': wide }"
    :aria-label="title" @cancel.prevent="emit('close')" @click.self="emit('close')"
  >
    <section class="dialog-surface">
      <header class="dialog-heading">
        <h2>{{ title }}</h2>
        <button class="icon-button" aria-label="关闭" @click="emit('close')"><X :size="21" /></button>
      </header>
      <slot />
    </section>
  </dialog>
</template>
