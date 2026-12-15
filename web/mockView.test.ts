import assert from 'node:assert/strict'
import test from 'node:test'
import { caHint, confirmMockLeave, mockMark } from './src/mockView.ts'

test('ca hint depends on capture and mock', () => {
  assert.equal(caHint(false, false), '抓包关闭时不需要安装证书')
  assert.equal(caHint(false, true), '命中 Mock 规则的 HTTPS 需要安装证书')
  assert.equal(caHint(true, true), '')
})

test('mock mark is present only when a rule ran', () => {
  assert.equal(mockMark('GET api.example.com/a'), 'Mock')
  assert.equal(mockMark(undefined), '')
  assert.equal(mockMark(''), '')
})

test('leaving a dirty mock editor asks and honors cancel', () => {
  const asked: string[] = []
  assert.equal(
    confirmMockLeave(false, () => {
      asked.push('unused')
      return false
    }),
    true,
  )
  assert.deepEqual(asked, [])
  assert.equal(
    confirmMockLeave(true, (message) => {
      asked.push(message)
      return false
    }),
    false,
  )
  assert.deepEqual(asked, ['未保存的修改会丢失，继续？'])
  assert.equal(confirmMockLeave(true, () => true), true)
})
