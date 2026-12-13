import assert from 'node:assert/strict'
import test from 'node:test'
import {
  decodePayload,
  directionLabel,
  displayDuration,
  formatHex,
  appendMessages,
  followUpAction,
  followUpAfter,
  messageEventAfter,
  messageLoadCurrent,
  messageLoadGeneration,
  opcodeLabel,
  showDropped,
} from './src/wsMessages.ts'

test('hex and labels', () => {
  assert.equal(formatHex(new Uint8Array([0, 15, 255])), '00 0f ff')
  assert.equal(formatHex(new Uint8Array()), '')
  assert.equal(directionLabel('client'), '发送')
  assert.equal(directionLabel('server'), '接收')
  assert.equal(opcodeLabel('text'), '文本')
  assert.equal(opcodeLabel('binary'), '二进制')
  assert.equal(opcodeLabel('ping'), 'Ping')
  assert.equal(opcodeLabel('pong'), 'Pong')
})

test('dropped notice', () => {
  assert.equal(showDropped([], false), false)
  assert.equal(showDropped([{ seq: 1 }], true), false)
  assert.equal(showDropped([{ seq: 2 }], true), true)
  assert.equal(showDropped([{ seq: 4 }], false), true)
})

test('open websocket duration uses now', () => {
  const started = '2026-12-13T00:00:00.000Z'
  const flow = { websocket: true, started_at: started, duration_ms: 0 }
  assert.equal(displayDuration(flow, Date.parse(started) + 1500), 1500)
  assert.equal(displayDuration({ ...flow, finished_at: started, duration_ms: 9 }, Date.parse(started) + 1500), 9)
  assert.equal(displayDuration({ started_at: started, duration_ms: 9 }, Date.parse(started) + 1500), 9)
})

test('decode payload', () => {
  assert.deepEqual(decodePayload('aGk='), new Uint8Array([104, 105]))
  assert.deepEqual(decodePayload(''), new Uint8Array())
})

test('incremental load does not cancel an in-flight full reload', () => {
  let generation = 0
  const initial = messageLoadGeneration(generation, true)
  generation = initial
  const reset = messageLoadGeneration(generation, true)
  generation = reset
  const incremental = messageLoadGeneration(generation, false)
  generation = incremental

  assert.equal(messageLoadCurrent(reset, generation, 'a', 'a'), true)
  assert.equal(messageLoadCurrent(incremental, generation, 'a', 'a'), true)
  assert.equal(messageLoadCurrent(initial, generation, 'a', 'a'), false)

  const gapRefetch = messageLoadGeneration(generation, true)
  generation = gapRefetch
  assert.equal(messageLoadCurrent(incremental, generation, 'a', 'a'), false)
  assert.equal(messageLoadCurrent(reset, generation, 'a', 'a'), false)
  assert.equal(messageLoadCurrent(gapRefetch, generation, 'a', 'a'), true)
  assert.equal(messageLoadCurrent(gapRefetch, generation, 'a', 'b'), false)
})

test('reset follow-up replaces and a non-reset page without a gap appends', () => {
  assert.equal(followUpAction(true, true), 'replace')
  assert.equal(followUpAction(true, false), 'replace')
  assert.equal(followUpAction(false, false), 'append')
  assert.equal(followUpAction(false, true), 'refetch')
})

test('a message event on an empty list stays incremental', () => {
  assert.equal(messageEventAfter([]), 0)
  assert.equal(messageEventAfter([{ seq: 4 }]), 4)
  assert.equal(messageLoadGeneration(3, false), 3)
})

test('late full reload follow-up appends newer messages without advancing generation', () => {
  let generation = 0
  const full = messageLoadGeneration(generation, true)
  generation = full
  const applied = [{ seq: 1 }]
  const after = followUpAfter(applied)
  assert.equal(after, 1)
  assert.equal(followUpAfter([]), 0)

  const follow = messageLoadGeneration(generation, false)
  generation = follow
  assert.equal(follow, full)
  assert.equal(messageLoadCurrent(follow, generation, 'a', 'a'), true)

  const kept = appendMessages(applied, [{ seq: 1 }, { seq: 2 }])
  assert.deepEqual(
    kept.map((message) => message.seq),
    [1, 2],
  )

  const newer = messageLoadGeneration(generation, true)
  generation = newer
  assert.equal(messageLoadCurrent(follow, generation, 'a', 'a'), false)
  assert.equal(messageLoadCurrent(newer, generation, 'a', 'a'), true)

  const incremental = messageLoadGeneration(full, false)
  assert.equal(incremental, full)
  assert.equal(messageLoadCurrent(full, incremental, 'a', 'a'), true)
})
