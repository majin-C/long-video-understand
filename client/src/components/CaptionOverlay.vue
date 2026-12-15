<script setup>
import { computed, ref } from 'vue'

const props = defineProps({ text: String, offset: { type: Object, required: true }, disabled: Boolean })
const emit = defineEmits(['grab', 'move'])
const drag = ref(null)

const style = computed(() => {
  const { x, y } = drag.value?.offset ?? props.offset
  const left = 50 + x
  // 与导出字幕使用同一个画面锚点和左右边距，靠近边缘时给长字幕换行。
  return { left: left + '%', top: (88 + y) + '%', maxWidth: Math.min(left - 3, 97 - left) * 2 + '%' }
})

function limitOffset(x, y) {
  // 坐标以画面的百分比存储，和后端校验使用相同范围。
  return { x: Math.round(Math.max(-35, Math.min(35, x))), y: Math.round(Math.max(-76, Math.min(7, y))) }
}

function beginDrag(event) {
  if (props.disabled || !event.isPrimary || event.button !== 0) return
  const { width, height } = event.currentTarget.parentElement.getBoundingClientRect()
  if (!width || !height) return
  // 捕获指针后，手指或鼠标离开字幕也能继续拖动。以按下时的位置为起点，避免字幕跳到指针下。
  event.currentTarget.setPointerCapture(event.pointerId)
  drag.value = { id: event.pointerId, x: event.clientX, y: event.clientY, width, height, origin: props.offset, offset: props.offset }
  emit('grab')
}

function updateDrag(event) {
  const current = drag.value
  if (current?.id !== event.pointerId) return
  current.offset = limitOffset(
    current.origin.x + (event.clientX - current.x) / current.width * 100,
    current.origin.y + (event.clientY - current.y) / current.height * 100
  )
}

function commitOffset(offset) {
  if (!props.disabled && (offset.x !== props.offset.x || offset.y !== props.offset.y)) emit('move', offset)
}

function endDrag(event) {
  if (drag.value?.id !== event.pointerId) return
  updateDrag(event)
  const { offset } = drag.value
  drag.value = null
  // 只在拖动结束时更新草稿和撤销记录，拖动过程仅移动预览。
  commitOffset(offset)
}

function cancelDrag(event) {
  if (drag.value?.id === event.pointerId) drag.value = null
}

const arrowOffsets = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }
function nudge(event) {
  if (!Object.hasOwn(arrowOffsets, event.key)) return
  event.preventDefault()
  const [x, y] = arrowOffsets[event.key]
  emit('grab')
  commitOffset(limitOffset(props.offset.x + x, props.offset.y + y))
}
</script>

<template>
  <button type="button" class="caption" :class="{ dragging: drag }" :style="style" :disabled="disabled"
    aria-label="调整字幕位置，可拖动或使用方向键" @pointerdown.stop="beginDrag" @pointermove="updateDrag"
    @pointerup="endDrag" @pointercancel="cancelDrag" @lostpointercapture="cancelDrag" @keydown="nudge">
    {{ text }}
  </button>
</template>

<style scoped>
.caption {
  position: absolute;
  transform: translate(-50%, -50%);
  width: max-content;
  padding: .15em .4em;
  border: 0;
  border-radius: .2em;
  background: #000a;
  color: white;
  font-size: clamp(.75rem, 1.6vw, 1.25rem);
  line-height: 1.3;
  text-align: center;
  overflow-wrap: anywhere;
  cursor: grab;
  touch-action: none;
  user-select: none;
}
.caption.dragging { cursor: grabbing; }
.caption:disabled, .caption:not(:disabled):active { opacity: 1; }
</style>
