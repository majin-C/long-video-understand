import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { apiRequest, requireSuccess } from './api.js'

// Go 端分别用空转写文本和排队文案表示两个异步任务已受理。
// 新视频字段为 null，转写即使只有一个字也属于已完成的结果。
function taskState(value) {
  if (value == null) return 'idle'
  if (value === '' || value.startsWith('任务已进入消息队列')) return 'pending'
  if (/^任务(处理|提交)失败/.test(value)) return 'failed'
  return 'done'
}

const goals = {
  通用: '',
  课程: '按课程内容梳理核心概念、关键例题和复习要点，并引用视频时间戳。',
  会议: '提炼会议议题和决议，整理明确提及的待办、负责人和时间，并引用视频时间戳。'
}

export function useVideos(user, settings, notify) {
  const videos = ref([])
  const loading = ref(false)
  const listError = ref('')
  const downloading = ref(null)
  const result = ref(null)
  const submitting = new Set()
  const resultVideo = computed(() => videos.value.find(item => item.id === result.value?.id))
  let timer
  let request
  let session = 0

  // 一个定时器同时跟踪所有处理中任务。切换页面保留轮询，切换账号和卸载时立即取消。
  function cancelRefresh() {
    clearTimeout(timer)
    request?.abort()
  }

  function scheduleRefresh() {
    clearTimeout(timer)
    if (videos.value.some(item => item.ai === 'pending' || item.text === 'pending')) {
      timer = setTimeout(refreshVideos, 3000)
    }
  }

  function reportCompletion(previous, item, kind) {
    if (previous?.[kind] !== 'pending' || !['done', 'failed'].includes(item[kind])) return
    const failed = item[kind] === 'failed'
    const name = kind === 'text' ? '文字转写' : 'AI 总结'
    if (failed || settings.value.notify) {
      notify(item.filename + ' · ' + name + (failed ? '失败' : '完成'), failed)
    }
    if (settings.value.autoOpen && !result.value && !document.querySelector('dialog[open]')) {
      result.value = { id: item.id, kind }
    }
  }

  async function refreshVideos() {
    cancelRefresh()
    if (!user.value) return
    const controller = new AbortController()
    request = controller
    loading.value = true
    try {
      const response = await apiRequest('/media/list', { signal: controller.signal })
      await requireSuccess(response)
      const data = await response.json()
      if (controller.signal.aborted) return
      const previous = new Map(videos.value.map(item => [item.id, item]))
      videos.value = data.map(file => {
        const item = { ...file, text: taskState(file.transcriptText), ai: taskState(file.aiSummary) }
        for (const kind of ['text', 'ai']) {
          if (submitting.has(item.id + ':' + kind)) item[kind] = 'pending'
          reportCompletion(previous.get(item.id), item, kind)
        }
        return item
      })
      if (result.value && !resultVideo.value) result.value = null
      listError.value = ''
    } catch (error) {
      if (controller.signal.aborted) return
      if (!listError.value && videos.value.length) notify(error.message, true)
      listError.value = error.message
    } finally {
      if (!controller.signal.aborted) {
        loading.value = false
        scheduleRefresh()
      }
    }
  }

  async function viewResult(item, kind) {
    result.value = { id: item.id, kind }
    // 查看历史报告或运行中任务时不重复提交。新任务使用后端保存的模型设置。
    if (item[kind] === 'done' || item[kind] === 'pending') return
    const needsTranscription = item.text !== 'done'
    const activeSession = session
    const key = item.id + ':' + kind
    const oldState = item[kind]
    submitting.add(key)
    item[kind] = 'pending'
    // 用户点击「提取文字」或「AI 总结」后直接提交。若需要转写，附上接口要求的云端转写确认参数。
    const query = new URLSearchParams({ id: item.id, ...(needsTranscription ? { confirm: 'true' } : {}) })
    if (kind === 'ai' && goals[settings.value.mode]) query.set('goal', goals[settings.value.mode])
    try {
      const endpoint = kind === 'ai' ? '/debug/ai' : '/debug/transcribe'
      const response = await apiRequest(endpoint + '?' + query, { method: 'POST' })
      // 另一个页面已提交的同一任务仍可在本页查看进度。
      if (response.status !== 409) await requireSuccess(response)
    } catch (error) {
      if (session !== activeSession) return
      const current = videos.value.find(video => video.id === item.id)
      if (current) current[kind] = oldState
      if (result.value?.id === item.id && result.value.kind === kind) result.value = null
      notify(error.message, true)
    } finally {
      if (session === activeSession) {
        submitting.delete(key)
        await refreshVideos()
      }
    }
  }

  async function removeVideo(item) {
    const query = new URLSearchParams({ id: item.id })
    await requireSuccess(await apiRequest('/media/delete?' + query, { method: 'DELETE' }))
    videos.value = videos.value.filter(video => video.id !== item.id)
    notify('视频已删除')
    await refreshVideos()
  }

  async function downloadAudio(item) {
    if (downloading.value != null) return
    downloading.value = item.id
    try {
      const response = await apiRequest('/debug/download?id=' + item.id)
      await requireSuccess(response)
      const address = URL.createObjectURL(await response.blob())
      const link = document.createElement('a')
      link.href = address
      link.download = item.filename.replace(/\.[^/.]+$/, '') + '.mp3'
      link.click()
      setTimeout(() => URL.revokeObjectURL(address), 1000)
    } catch (error) {
      notify(error.message, true)
    } finally {
      downloading.value = null
    }
  }

  watch(user, () => {
    session++
    submitting.clear()
    result.value = null
    videos.value = []
    listError.value = ''
    loading.value = false
    refreshVideos()
  }, { immediate: true })
  onBeforeUnmount(() => {
    session++
    cancelRefresh()
  })
  return { videos, loading, listError, result, resultVideo, downloading, refreshVideos, viewResult, removeVideo, downloadAudio }
}
