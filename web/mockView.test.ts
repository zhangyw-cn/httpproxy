import assert from 'node:assert/strict'
import test from 'node:test'
import { caHint, mockMark } from './src/mockView.ts'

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
