import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { captureActionLabel, captureRulesDirty, captureRulesPayload, hostRuleIssues, rulesMark } from './src/capture.ts'
import type { ConfigValues } from './src/types.ts'

const file: ConfigValues = {
  proxy: '127.0.0.1:8080',
  ui: '127.0.0.1:8081',
  max_flows: 1000,
  max_body: 1048576,
  theme: 'dark',
  capture: false,
  capture_empty: 'all',
  capture_https: 'decrypt',
  capture_hosts: ['example.com', '*.example.com', 'a.b.example.com', 'example.com:8443'],
  hosts_profile: '',
  capture_ws_ping: false,
  max_ws_messages: 1000,
}

describe('rulesMark', () => {
  it('says the config is loading', () => {
    assert.deepEqual(rulesMark(null), { active: false, lines: ['正在读取配置'] })
  })

  it('says the config failed to load and ignores the file', () => {
    assert.deepEqual(rulesMark(file, true), { active: false, lines: ['无法读取配置'] })
  })

  it('lists every host and stays active while capture is paused', () => {
    const got = rulesMark(file)
    assert.equal(got.active, true)
    assert.deepEqual(got.lines, [
      '空规则：抓全部',
      '未抓 HTTPS：解密',
      '主机：',
      'example.com',
      '*.example.com',
      'a.b.example.com',
      'example.com:8443',
    ])
    assert.equal(got.lines.some((line) => line.includes('抓包已暂停')), false)
    assert.equal(got.lines.some((line) => line.includes('等 4 条')), false)
  })

  it('is active for a non-default empty rule and tunnel with no hosts', () => {
    const got = rulesMark({
      ...file,
      capture: true,
      capture_empty: 'none',
      capture_https: 'tunnel',
      capture_hosts: [],
    })
    assert.equal(got.active, true)
    assert.deepEqual(got.lines, ['空规则：不抓', '未抓 HTTPS：隧道', '主机：无'])
  })

  it('stays inactive for defaults even when capture is paused', () => {
    const got = rulesMark({ ...file, capture: false, capture_hosts: [] })
    assert.deepEqual(got, {
      active: false,
      lines: ['空规则：抓全部', '未抓 HTTPS：解密', '主机：无'],
    })
  })
})

describe('captureActionLabel', () => {
  it('names the action the button will take', () => {
    assert.equal(captureActionLabel(true), '暂停抓包')
    assert.equal(captureActionLabel(false), '开始抓包')
    assert.equal(captureActionLabel(null), '开始抓包')
  })
})

describe('captureRulesPayload', () => {
  it('trims and drops blank lines, keeping order', () => {
    const got = captureRulesPayload('none', 'tunnel', ' Example.com \n\n *.example.com \n')
    assert.deepEqual(got, {
      capture_empty: 'none',
      capture_https: 'tunnel',
      capture_hosts: ['Example.com', '*.example.com'],
    })
  })

  it('returns exactly the three rule keys', () => {
    const got = captureRulesPayload('all', 'decrypt', '   ')
    assert.deepEqual(got, { capture_empty: 'all', capture_https: 'decrypt', capture_hosts: [] })
    assert.deepEqual(Object.keys(got).sort(), ['capture_empty', 'capture_hosts', 'capture_https'])
  })
})

describe('hostRuleIssues', () => {
  it('accepts empty text and blank lines', () => {
    assert.deepEqual(hostRuleIssues(''), [])
    assert.deepEqual(hostRuleIssues(' \n\t\n'), [])
  })

  it('strips a surrounding next-line character the way the server does', () => {
    const wrapped = '\u0085 example.com \u0085'
    assert.deepEqual(hostRuleIssues(wrapped), [])
    assert.deepEqual(hostRuleIssues('\u0085'), [])
    assert.deepEqual(captureRulesPayload('all', 'decrypt', wrapped).capture_hosts, ['example.com'])
  })

  it('accepts a wildcard, a port, and a bracketed IPv6', () => {
    assert.deepEqual(hostRuleIssues('*.example.com'), [])
    assert.deepEqual(hostRuleIssues('example.com:8443'), [])
    assert.deepEqual(hostRuleIssues('[::1]:443'), [])
  })

  it('treats a missing port and an explicit port as different rules', () => {
    assert.deepEqual(hostRuleIssues('example.com\nexample.com:443'), [])
  })

  it('rejects a bare star, a scheme, a path, and a zero-padded port', () => {
    assert.deepEqual(hostRuleIssues('*'), ['第 1 行：主机规则不合法'])
    assert.deepEqual(hostRuleIssues('https://example.com'), ['第 1 行：主机规则不合法'])
    assert.deepEqual(hostRuleIssues('example.com/a'), ['第 1 行：主机规则不合法'])
    assert.deepEqual(hostRuleIssues('example.com:0443'), ['第 1 行：主机规则不合法'])
  })

  it('flags the later case-insensitive duplicate, including surrounding spaces', () => {
    assert.deepEqual(hostRuleIssues('Example.com\nexample.com'), ['第 2 行：主机规则重复'])
    assert.deepEqual(hostRuleIssues('*.Example.com\n*.example.com'), ['第 2 行：主机规则重复'])
    assert.deepEqual(hostRuleIssues('example.com\n example.com '), ['第 2 行：主机规则重复'])
  })

  it('counts a blank line in the line number', () => {
    assert.deepEqual(hostRuleIssues('example.com\n\nexample.com'), ['第 3 行：主机规则重复'])
  })

  it('treats bracketed IPv6 spellings of the same address as duplicates', () => {
    assert.deepEqual(hostRuleIssues('[::1]\n[0:0:0:0:0:0:0:1]'), ['第 2 行：主机规则重复'])
    assert.deepEqual(hostRuleIssues('[::ffff:127.0.0.1]\n127.0.0.1'), ['第 2 行：主机规则重复'])
  })

  it('rejects an unbracketed IPv6 line instead of calling it a duplicate', () => {
    assert.deepEqual(hostRuleIssues('[::1]\n0:0:0:0:0:0:0:1'), ['第 2 行：主机规则不合法'])
  })

  it('does not call two invalid lines duplicates', () => {
    assert.deepEqual(hostRuleIssues('*\n*'), ['第 1 行：主机规则不合法', '第 2 行：主机规则不合法'])
  })

  it('reports only the length error when the trimmed line exceeds 253 bytes', () => {
    assert.deepEqual(hostRuleIssues('a'.repeat(254)), ['第 1 行：主机规则不能超过 253 个字符'])
  })

  it('reports the 100-rule limit once when every line is otherwise valid', () => {
    const text = Array.from({ length: 101 }, (_, i) => `h${i}.example.com`).join('\n')
    assert.deepEqual(hostRuleIssues(text), ['主机规则最多 100 条'])
  })
})

describe('captureRulesDirty', () => {
  const saved = {
    capture_empty: 'all' as const,
    capture_https: 'decrypt' as const,
    capture_hosts: ['Example.com', 'a.test'],
  }

  it('ignores blank lines and surrounding spaces', () => {
    assert.equal(captureRulesDirty(
      { capture_empty: 'all', capture_https: 'decrypt', capture_hosts: ['example.com'] },
      'all',
      'decrypt',
      ' example.com \n\n',
    ), false)
  })

  it('sees a mode change, a case change, and a reordering as edits', () => {
    assert.equal(captureRulesDirty(saved, 'none', 'decrypt', 'Example.com\na.test'), true)
    assert.equal(captureRulesDirty(saved, 'all', 'tunnel', 'Example.com\na.test'), true)
    assert.equal(captureRulesDirty(saved, 'all', 'decrypt', 'example.com\na.test'), true)
    assert.equal(captureRulesDirty(saved, 'all', 'decrypt', 'a.test\nExample.com'), true)
  })

  it('is clean when the payload matches', () => {
    assert.equal(captureRulesDirty(saved, 'all', 'decrypt', 'Example.com\na.test'), false)
  })
})
