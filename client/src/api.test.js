import assert from 'node:assert/strict'
import test from 'node:test'
import { apiRequest, readImportProgress } from './api.js'

test('API network failures produce an actionable message', async () => {
  globalThis.localStorage = { getItem: () => null }
  globalThis.fetch = async () => {
    throw new TypeError('fetch failed')
  }

  await assert.rejects(apiRequest('/health'), /请确认后端已启动且地址配置正确/)
})

test('流式导入可以跨网络分块读取进度和完成标识', async () => {
  // 同时覆盖一条消息跨包、单次读取多条消息和末尾换行。
  const bytes = new TextEncoder().encode('{"stage":"audio","done":15,"total":60}\n{"stage":"save"}\n{"stage":"complete"}\n')
  const stream = new ReadableStream({
    start(controller) {
      controller.enqueue(bytes.slice(0, 12))
      controller.enqueue(bytes.slice(12))
      controller.close()
    }
  })
  const updates = []
  await readImportProgress(new Response(stream), event => updates.push(event))
  assert.deepEqual(updates, [{ stage: 'audio', done: 15, total: 60 }, { stage: 'save' }])
})

test('导入失败和流中断不能视作完成', async () => {
  // HTTP 状态可能已经是 200，最终结果由最后一条业务事件决定。
  const failed = new Response('{"stage":"error","message":"保存失败"}\n')
  await assert.rejects(readImportProgress(failed, () => {}), /保存失败/)
  const interrupted = new Response('{"stage":"merge","done":2,"total":2}\n')
  await assert.rejects(readImportProgress(interrupted, () => {}), /导入连接中断/)
})
