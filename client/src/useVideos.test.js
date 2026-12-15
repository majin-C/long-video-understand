import assert from 'node:assert/strict'
import test from 'node:test'
import { createRenderer, ref } from 'vue'
import { useVideos } from './useVideos.js'

test('任务直接提交，查看历史结果不重复请求模型', async t => {
  // 只记录发出的请求，用内存数据代替服务器，避免向用户的账号提交真实分析任务。
  // 测试在没有 window.confirm 的 Node 环境执行，保证提交过程无需浏览器确认框。
  const requests = []
  const files = [{ id: 1, transcriptText: null, aiSummary: null }]
  t.mock.method(globalThis, 'fetch', async address => {
    const url = new URL(address, 'http://localhost')
    if (url.pathname === '/api/media/list') return Response.json(files)
    requests.push([url.pathname.replace(/^\/api/, ''), Object.fromEntries(url.searchParams)])
    return new Response('ok')
  })
  const settings = ref({ mode: '通用' })
  // 让组合函数在 Vue 实例中运行，保留真实的监听、刷新和卸载逻辑。
  let state
  const renderer = createRenderer({ createComment: () => ({}), insert() {}, remove() {} })
  const app = renderer.createApp({
    setup() {
      state = useVideos(ref({ id: 1 }), settings, () => {})
      return () => null
    }
  })
  app.mount({})
  t.after(() => app.unmount())
  await state.refreshVideos()
  await state.viewResult(state.videos.value[0], 'ai')
  await state.viewResult(state.videos.value[0], 'text')
  // 切换模式只影响总结目标，服务地址和模型名称都不能进入请求 URL。
  settings.value.mode = '会议'
  await state.viewResult(state.videos.value[0], 'ai')
  files[0].aiSummary = '已有总结'
  await state.refreshVideos()
  await state.viewResult(state.videos.value[0], 'ai')
  assert.deepEqual(requests, [
    ['/debug/ai', { id: '1', confirm: 'true' }],
    ['/debug/transcribe', { id: '1', confirm: 'true' }],
    ['/debug/ai', { id: '1', confirm: 'true', goal: '提炼会议议题和决议，整理明确提及的待办、负责人和时间，并引用视频时间戳。' }]
  ])
})
