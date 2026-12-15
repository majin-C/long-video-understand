<script setup>
import { computed, onBeforeUnmount, ref } from 'vue'

const props = defineProps({
  kind: { type: String, required: true },
  steps: Array,
  compact: Boolean
})

// 把可以跳过的处理步骤归到同一阶段。下载视频和音频各有独立总大小，
// 并行的 ASR 与 OCR 也各用一根进度条，避免把不同单位的工作量相加。
const phases = {
  link: ['resolve', 'download video audio', 'convert', 'save'],
  local: ['upload', 'merge', 'save'],
  text: ['queued', 'read', 'asr', 'write'],
  ai: ['queued', 'read', 'asr ocr', 'index', 'retrieve plan', 'generate review', 'write']
}
const titles = {
  resolve: '正在解析链接', download: '正在下载媒体', video: '正在下载视频', audio: '正在下载音频',
  convert: '正在处理音视频', save: '正在保存至视频库', upload: '正在上传视频', merge: '正在合并分片',
  queued: '等待任务开始', read: '正在读取视频', waiting: '等待视频解析完成', retry: '等待自动重试',
  asr: '语音转写', ocr: '关键帧识别', index: '正在构建索引', retrieve: '正在检索证据',
  plan: '正在制定计划', generate: '正在生成总结', review: '正在校验总结', write: '正在保存结果'
}
const units = { merge: '片', asr: '段', ocr: '帧', index: '块' }
const transfer = ['upload', 'download', 'video', 'audio']

// 只对随当前页面开始的导入计时。重新打开后台任务弹窗时，不能把窗口打开时间当成任务开始时间。
const elapsed = ref(0)
if (props.kind === 'local' || props.kind === 'link') {
  const start = Date.now()
  const timer = setInterval(() => { elapsed.value = Math.floor((Date.now() - start) / 1000) }, 1000)
  onBeforeUnmount(() => clearInterval(timer))
}

function bytes(value) {
  if (!value) return '0 B'
  const n = Math.min(3, Math.floor(Math.log(value) / Math.log(1024)))
  return (value / 1024 ** n).toFixed(n ? 1 : 0) + ' ' + ['B', 'KB', 'MB', 'GB'][n]
}

const meters = computed(() => {
  const phasesForTask = phases[props.kind]
  const steps = props.steps?.length ? props.steps : [{ stage: 'queued' }]
  return steps.map(({ stage, done = 0, total = 0, speed }) => {
    let label = titles[stage]
    if (stage === 'asr' && !total) label = '正在切分音频'
    if (stage === 'ocr' && !total) label = '正在提取关键帧'
    if (['generate', 'review', 'retry'].includes(stage) && done) label += ' · 第 ' + done + ' 轮'
    const phase = phasesForTask.findIndex(group => group.split(' ').includes(stage)) + 1
    // 下载器未返回总量时只显示实际传输量，阶段条表示流水线位置，不按计时器虚增百分比。
    const percent = total > 0 ? Math.min(100, Math.floor(done / total * 100)) : null
    const caption = phase ? '阶段 ' + phase + ' / ' + phasesForTask.length : '等待中'
    let detail = ''
    if (transfer.includes(stage)) {
      detail = (total ? bytes(done) + ' / ' + bytes(total) : '已传输 ' + bytes(done))
      if (speed > 0) detail += ' · ' + bytes(speed) + '/s'
    } else if (total) {
      detail = done + ' / ' + total + ' ' + units[stage]
    }
    // 列表左侧已有任务名称，转写进度优先显示已处理的分段数，避免并排重复“转写”。
    if (props.compact && props.kind === 'text' && stage === 'asr' && total) label = detail
    return { stage, label, detail, caption, percent, phase, count: phasesForTask.length }
  })
})
</script>

<template>
  <div class="task-progress" :class="{ compact }">
    <div v-for="meter in meters" :key="meter.stage" class="meter">
      <div class="meter-heading">
        <span>{{ meter.label }}</span>
        <strong>{{ meter.percent == null ? meter.caption : meter.percent + '%' }}</strong>
      </div>
      <div class="meter-track" role="progressbar" :aria-label="meter.label"
        :aria-valuenow="meter.percent" :aria-valuetext="meter.detail || meter.caption">
        <span v-if="meter.percent != null" class="meter-fill" :style="{ width: meter.percent + '%' }"></span>
        <template v-else>
          <i v-for="i in meter.count" :key="i" :class="{ passed: i < meter.phase, active: i === (meter.phase || 1) }"></i>
        </template>
      </div>
      <div v-if="!compact && (meter.detail || elapsed)" class="meter-meta">
        <span>{{ meter.detail }}</span>
        <span v-if="elapsed">已用时 {{ Math.floor(elapsed / 60) }}:{{ String(elapsed % 60).padStart(2, '0') }}</span>
        <span v-else-if="kind === 'text' || kind === 'ai'">{{ meter.caption }}</span>
      </div>
    </div>
  </div>
</template>
