import assert from 'node:assert/strict'
import test from 'node:test'
import { decodePayload, directionLabel, displayDuration, formatHex, opcodeLabel, showDropped } from './src/wsMessages.ts'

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
