<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { apiRequest, apiURL, requireSuccess } from '../api.js'
import AppDialog from './AppDialog.vue'
import CaptionOverlay from './CaptionOverlay.vue'

const props = defineProps({ item: { type: Object, required: true } })
const emit = defineEmits(['close'])
const state = ref(null)
const draft = ref(null)
const plan = ref(null)
const selection = ref([])
const undo = ref([])
const player = ref(null)
const videoAspect = ref(16 / 9)
const playing = ref(false)
const caption = ref('')
// 暂停在无字幕的时间点时，以首句作位置预览，打开剪辑器后就能拖动。
const previewCaption = computed(() => caption.value || (playing.value ? '' : plan.value?.captions[0]?.text))
const activeSentence = ref(null)
const cursor = ref(0)
const revision = ref(0)
const exported = ref(null)
const busy = ref(false)
const waiting = ref(false)
const error = ref('')
const note = ref('')
const dirty = ref(false)
const root = '/media/' + props.item.id
let timer
let disposed = false
let preview = 0

const clone = value => JSON.parse(JSON.stringify(value))
const seconds = ms => (ms / 1000).toFixed(2) + ' 秒'
async function json(path, method = 'GET', value) {
  const response = await requireSuccess(await apiRequest(path, value === undefined ? { method } : {
    method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(value)
  }))
  return response.json()
}

async function load() {
  clearTimeout(timer)
  try {
    const response = await apiRequest(root + '/editor')
    if (disposed) return
    if (response.status === 409) {
      if (waiting.value) {
        const files = await json('/media/list')
        const result = files.find(file => file.id === props.item.id)?.transcriptText
        if (result?.startsWith('任务处理失败') || result?.startsWith('任务提交失败')) {
          waiting.value = false
          error.value = result
        } else timer = setTimeout(load, 1800)
      }
      return
    }
    await requireSuccess(response)
    const loaded = await response.json()
    if (disposed) return
    state.value = loaded.timeline
    draft.value = loaded.draft
    plan.value = loaded.plan
    revision.value = loaded.revision
    exported.value = loaded.export || null
    if (exported.value && ['queued', 'rendering'].includes(exported.value.status)) pollExport()
    waiting.value = false
  } catch (problem) {
    waiting.value = false
    error.value = problem.message
  }
}
onMounted(load)
onBeforeUnmount(() => { disposed = true; clearTimeout(timer) })

async function transcribe() {
  waiting.value = true
  error.value = ''
  try {
    // 点击「生成句级转写」即提交请求，并附上接口要求的云端转写确认参数。
    const response = await apiRequest(root + '/transcript', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ confirm: true })
    })
    if (response.status !== 409) await requireSuccess(response)
    await load()
  } catch (problem) {
    waiting.value = false
    error.value = problem.message
  }
}

// 草稿包含剪辑选项和字幕位置，后端返回预览和导出共用的计划。
async function change(next, remember = true) {
  if (busy.value) return
  if (remember) undo.value.push(clone(draft.value))
  draft.value = next
  dirty.value = true
  note.value = ''
  const current = ++preview
  try {
    const data = await json(root + '/preview', 'POST', { draft: next, revision: revision.value })
    if (preview !== current || disposed) return
    plan.value = data.plan
    error.value = ''
    syncPlayer()
  } catch (problem) {
    if (preview === current) error.value = problem.message
  }
}

function deleteSelection() {
  if (!selection.value.length || busy.value) return
  const deleted = [...new Set([...draft.value.deleted || [], ...selection.value])]
  change({ ...draft.value, deleted })
  selection.value = []
}

function restore(id) {
  change({ ...draft.value, deleted: draft.value.deleted.filter(value => value !== id) })
}

function select(id, checked) {
  selection.value = checked ? [...selection.value, id] : selection.value.filter(value => value !== id)
}

function readVideoAspect() {
  const { videoWidth, videoHeight } = player.value
  if (videoWidth && videoHeight) videoAspect.value = videoWidth / videoHeight
  syncPlayer()
}

// 播放器使用原片坐标，进度条和字幕使用剪后坐标。
function syncPlayer() {
  if (!player.value || !plan.value) return
  const position = Math.round(player.value.currentTime * 1000)
  let elapsed = 0
  for (const range of plan.value.keep) {
    if (position < range.startMs) {
      if (!player.value.paused) player.value.currentTime = range.startMs / 1000
      cursor.value = elapsed
      caption.value = ''
      activeSentence.value = null
      return
    }
    if (position < range.endMs) {
      cursor.value = elapsed + position - range.startMs
      const current = plan.value.captions.find(s => s.startMs <= cursor.value && s.endMs > cursor.value)
      caption.value = current?.text || ''
      activeSentence.value = current?.id ?? null
      return
    }
    elapsed += range.endMs - range.startMs
  }
  player.value.pause()
  cursor.value = elapsed
  caption.value = ''
  activeSentence.value = null
}

function seek(ms) {
  if (!player.value) return
  let time = Number(ms)
  for (const range of plan.value.keep) {
    const length = range.endMs - range.startMs
    if (time < length) {
      player.value.currentTime = (range.startMs + time) / 1000
      return
    }
    time -= length
  }
}

async function persist() {
  const response = await json(root + '/draft', 'PUT', { draft: draft.value, revision: revision.value })
  revision.value = response.revision
  plan.value = response.plan
  dirty.value = false
}

async function save(render) {
  busy.value = true
  note.value = ''
  error.value = ''
  ++preview
  try {
    if (dirty.value || revision.value === 0) await persist()
    if (render) {
      exported.value = await json(root + '/exports', 'POST', { revision: revision.value })
      pollExport()
    } else note.value = '草稿已保存'
  } catch (problem) {
    error.value = problem.message
  } finally {
    busy.value = false
  }
}

function pollExport() {
  clearTimeout(timer)
  if (disposed || !['queued', 'rendering'].includes(exported.value?.status)) return
  timer = setTimeout(async () => {
    try { exported.value = await json('/exports/' + exported.value.id) }
    catch (problem) { error.value = problem.message }
    pollExport()
  }, 1800)
}
</script>

<template>
  <AppDialog title="文本剪辑" class="video-editor" @close="emit('close')">
    <h3>{{ item.filename }}</h3>
    <p v-if="error" class="error-text" role="alert">{{ error }}</p>
    <div v-if="!state">
      <p v-if="waiting" role="status">正在生成句级时间轴…</p>
      <button v-else class="primary" @click="transcribe">生成句级转写</button>
    </div>
    <div v-else class="editor-grid">
      <section>
        <!-- 按原片比例限制预览尺寸，让字幕覆盖实际画面，避免把黑边算成可拖动区域。 -->
        <div class="player-wrap" :style="{ maxWidth: (videoAspect * 60) + 'dvh' }">
          <video ref="player" :src="apiURL(root + '/source')" controls playsinline preload="metadata"
            @loadedmetadata="readVideoAspect" @resize="readVideoAspect" @timeupdate="syncPlayer"
            @play="playing = true; syncPlayer()" @pause="playing = false"
            @error="error = '浏览器无法播放该原片，请使用兼容的 MP4 视频。'"></video>
          <CaptionOverlay v-if="previewCaption" :text="previewCaption" :offset="draft.captionOffset" :disabled="busy"
            @grab="player.pause()" @move="change({ ...draft, captionOffset: $event })" />
        </div>
        <p v-if="plan.captions.length" class="hint">拖动字幕调整整条视频的字幕位置。</p>
        <label class="form-field">剪后进度 {{ seconds(cursor) }} / {{ seconds(plan.durationMs) }}
          <input type="range" min="0" :max="plan.durationMs" :value="cursor" @input="seek($event.target.value)" />
        </label>
        <p class="hint">预计缩短 {{ seconds(state.durationMs - plan.durationMs) }}</p>
        <label><input type="checkbox" :checked="draft.compress" :disabled="busy"
          @change="change({ ...draft, compress: $event.target.checked })" /> 缩短长停顿</label>
        <label class="form-field">最短停顿（秒）
          <input type="number" min="0.5" max="60" step="0.1" :value="draft.minPauseMs / 1000" :disabled="busy"
            @change="change({ ...draft, minPauseMs: Math.round(Number($event.target.value) * 1000), excluded: [] })" />
        </label>
        <ul v-if="draft.compress && plan.pauses.length" class="pauses">
          <li v-for="(pause, i) in plan.pauses" :key="pause.startMs">
            <label><input type="checkbox" :checked="!draft.excluded?.includes(i)" :disabled="busy"
              @change="change({ ...draft, excluded: $event.target.checked ? (draft.excluded || []).filter(n => n !== i) : [...draft.excluded || [], i] })" />
              {{ seconds(pause.startMs) }} – {{ seconds(pause.endMs) }}</label>
          </li>
        </ul>
      </section>
      <section>
        <div class="editor-actions">
          <button class="outline" :disabled="!selection.length || busy" @click="deleteSelection">删除选中句</button>
          <button class="outline" :disabled="!undo.length || busy" @click="change(undo.pop(), false)">撤销</button>
        </div>
        <ol class="sentences" aria-label="转写句子" @keydown.delete.prevent="deleteSelection">
          <li v-for="sentence in state.sentences" :key="sentence.id" :class="{ removed: draft.deleted?.includes(sentence.id), current: activeSentence === sentence.id }">
            <button v-if="draft.deleted?.includes(sentence.id)" class="text-button" :disabled="busy" @click="restore(sentence.id)">恢复</button>
            <input v-else type="checkbox" :aria-label="'选中第 ' + sentence.id + ' 句'" :checked="selection.includes(sentence.id)"
              @change="select(sentence.id, $event.target.checked)" />
            <button class="text-button" @click="player.currentTime = sentence.startMs / 1000">{{ seconds(sentence.startMs) }}</button>
            <span>{{ sentence.text }}</span>
          </li>
        </ol>
      </section>
    </div>
    <div v-if="state" class="dialog-actions">
      <span v-if="note" role="status">{{ note }}</span>
      <span v-if="exported?.status === 'queued'">导出排队中</span>
      <span v-if="exported?.status === 'rendering'">正在渲染 {{ exported.progress }}%</span>
      <span v-if="exported?.status === 'failed'" role="alert">导出失败，可以重新导出。</span>
      <a v-if="exported?.status === 'done'" :href="apiURL('/exports/' + exported.id + '/download')">下载带字幕 MP4</a>
      <button class="outline" :disabled="busy" @click="save(false)">保存草稿</button>
      <button class="primary" :disabled="busy || !plan.captions.length" @click="save(true)">导出带字幕视频</button>
    </div>
    <p v-if="state && !plan.captions.length" class="hint">请恢复至少一句以导出。</p>
  </AppDialog>
</template>

<style scoped>
.video-editor { width:1200px; }
.editor-grid { display:grid; grid-template-columns:minmax(0, 2fr) minmax(260px, 1fr); gap:20px; }
.player-wrap { position:relative; margin-inline:auto; overflow:hidden; background:#111827; }
video { display:block; width:100%; }
.sentences, .pauses { overflow:auto; max-height:42vh; margin:8px 0; padding-left:0; list-style:none; }
.sentences { max-height:60dvh; }
.sentences li { display:flex; align-items:baseline; gap:8px; padding:8px 0; border-bottom:1px solid #e5e7eb; }
.sentences input, .pauses input, input[type="checkbox"] { width:auto; height:auto; }
.sentences .current { background: #edf5ff; }
.removed span { text-decoration:line-through; color:#64748b; }
.editor-actions, .dialog-actions { display:flex; align-items:center; gap:8px; flex-wrap:wrap; }
@media(max-width:820px) { .editor-grid { grid-template-columns:minmax(0, 1fr); } }
</style>
