import type { ConfigValues } from './types.ts'

/** Exactly the three rule keys PUT /api/capture/rules accepts. */
export interface CaptureRules {
  capture_empty: 'all' | 'none'
  capture_https: 'decrypt' | 'tunnel'
  capture_hosts: string[]
}

/**
 * JavaScript trim, plus U+0085 (NEL). Go's strings.TrimSpace removes NEL and
 * trim does not. Repeat so NEL mixed with other spaces is removed from both
 * ends. Keep trim() itself so U+FEFF still leaves the request.
 */
function trimHost(line: string): string {
  let value = line
  let previous = ''
  while (value !== previous) {
    previous = value
    value = value.trim().replaceAll(/^[\u0085]+|[\u0085]+$/g, '')
  }
  return value
}

/** Trims each line, drops blank lines, and keeps the input order. */
function splitHosts(hostsText: string): string[] {
  return hostsText
    .split('\n')
    .map((line) => trimHost(line))
    .filter((line) => line !== '')
}

export function rulesMark(
  file: ConfigValues | null,
  failed = false,
): { active: boolean; lines: string[] } {
  if (failed) return { active: false, lines: ['无法读取配置'] }
  if (file == null) return { active: false, lines: ['正在读取配置'] }

  const lines = [
    file.capture_empty === 'all' ? '空规则：抓全部' : '空规则：不抓',
    file.capture_https === 'decrypt' ? '未抓 HTTPS：解密' : '未抓 HTTPS：隧道',
  ]
  if (file.capture_hosts.length === 0) {
    lines.push('主机：无')
  } else {
    lines.push('主机：', ...file.capture_hosts)
  }
  const active =
    file.capture_hosts.length > 0 || file.capture_empty === 'none' || file.capture_https === 'tunnel'
  return { active, lines }
}

export function captureActionLabel(capture: boolean | null): '开始抓包' | '暂停抓包' {
  return capture ? '暂停抓包' : '开始抓包'
}

/** Builds the body for the capture-rules-only endpoint. */
export function captureRulesPayload(
  empty: 'all' | 'none',
  httpsMode: 'decrypt' | 'tunnel',
  hostsText: string,
): CaptureRules {
  return {
    capture_empty: empty,
    capture_https: httpsMode,
    capture_hosts: splitHosts(hostsText),
  }
}

/** True when the draft would write different rule fields than file. Blank lines and surrounding spaces do not count. */
export function captureRulesDirty(
  file: Pick<ConfigValues, 'capture_empty' | 'capture_https' | 'capture_hosts'>,
  empty: 'all' | 'none',
  httpsMode: 'decrypt' | 'tunnel',
  hostsText: string,
): boolean {
  const next = captureRulesPayload(empty, httpsMode, hostsText)
  if (next.capture_empty !== file.capture_empty || next.capture_https !== file.capture_https) return true
  if (next.capture_hosts.length !== file.capture_hosts.length) return true
  return next.capture_hosts.some((host, index) => host !== file.capture_hosts[index])
}

function parseV4(text: string): number[] | null {
  const parts = text.split('.')
  if (parts.length !== 4) return null
  const nums: number[] = []
  for (const part of parts) {
    if (!/^[0-9]+$/.test(part)) return null
    if (part.length > 1 && part.startsWith('0')) return null
    const value = Number(part)
    if (!Number.isInteger(value) || value > 255) return null
    nums.push(value)
  }
  return nums
}

function parseV6(input: string): Uint8Array | null {
  let text = input
  if (text.includes('.')) {
    const idx = text.lastIndexOf(':')
    if (idx < 0) return null
    const v4 = parseV4(text.slice(idx + 1))
    if (!v4) return null
    const hi = (v4[0] << 8) | v4[1]
    const lo = (v4[2] << 8) | v4[3]
    text = `${text.slice(0, idx + 1)}${hi.toString(16)}:${lo.toString(16)}`
  }
  const halves = text.split('::')
  if (halves.length > 2) return null
  const parseSide = (part: string): number[] | null => {
    if (part === '') return []
    const groups: number[] = []
    for (const group of part.split(':')) {
      if (group.length === 0 || group.length > 4 || /[^0-9a-fA-F]/.test(group)) return null
      groups.push(Number.parseInt(group, 16))
    }
    return groups
  }
  const head = parseSide(halves[0] ?? '')
  if (!head) return null
  let groups: number[]
  if (halves.length === 1) {
    if (head.length !== 8) return null
    groups = head
  } else {
    const tail = parseSide(halves[1] ?? '')
    if (!tail) return null
    if (head.length + tail.length > 7) return null
    groups = [...head, ...Array<number>(8 - head.length - tail.length).fill(0), ...tail]
  }
  const bytes = new Uint8Array(16)
  groups.forEach((group, index) => {
    bytes[index * 2] = (group >> 8) & 0xff
    bytes[index * 2 + 1] = group & 0xff
  })
  return bytes
}

/** Same text Go's net.IP.String produces for this host, or null when it is not an IP. */
function canonicalIP(host: string): string | null {
  const v4 = parseV4(host)
  if (v4) return v4.join('.')
  const v6 = parseV6(host)
  if (!v6) return null
  let mapped = v6[10] === 0xff && v6[11] === 0xff
  for (let i = 0; i < 10; i++) {
    if (v6[i] !== 0) mapped = false
  }
  if (mapped) return `${v6[12]}.${v6[13]}.${v6[14]}.${v6[15]}`
  const u16 = (index: number) => ((v6[index * 2] ?? 0) << 8) | (v6[index * 2 + 1] ?? 0)
  let zeroStart = 255
  let zeroEnd = 255
  for (let i = 0; i < 8; i++) {
    let j = i
    while (j < 8 && u16(j) === 0) j++
    if (j - i >= 2 && j - i > zeroEnd - zeroStart) {
      zeroStart = i
      zeroEnd = j
    }
  }
  let out = ''
  for (let i = 0; i < 8; i++) {
    if (i === zeroStart) {
      out += '::'
      i = zeroEnd
      if (i >= 8) break
    } else if (i > 0) {
      out += ':'
    }
    out += u16(i).toString(16)
  }
  return out
}

function validDNS(host: string): boolean {
  if (host === '' || host.startsWith('.') || host.endsWith('.')) return false
  for (const label of host.split('.')) {
    if (label === '' || label.length > 63 || label.startsWith('-') || label.endsWith('-')) return false
    if (!/^[A-Za-z0-9-]+$/.test(label)) return false
  }
  return true
}

function splitPattern(text: string): [string, string] | null {
  if (text.startsWith('[')) {
    const end = text.indexOf(']')
    if (end <= 1) return null
    const host = text.slice(1, end)
    const tail = text.slice(end + 1)
    if (tail === '') return [host, '']
    if (tail.length < 2 || tail[0] !== ':') return null
    const port = tail.slice(1)
    if (port === '') return null
    return [host, port]
  }
  if ([...text].filter((ch) => ch === ':').length > 1) return null
  const cut = text.indexOf(':')
  if (cut < 0) return [text, '']
  const port = text.slice(cut + 1)
  if (port === '') return null
  return [text.slice(0, cut), port]
}

/** Comparison key shared with internal/capture.parseRule, or null when the line is illegal. */
function ruleKey(text: string): string | null {
  for (const ch of text) {
    const cp = ch.codePointAt(0) ?? 0
    if (cp > 0x7f || /\s/u.test(ch)) return null
  }
  if (text.includes('://') || text.includes('/') || text.includes('@') || (text.includes('*') && !text.startsWith('*.'))) {
    return null
  }
  let wildcard = false
  let rest = text
  if (text.startsWith('*.')) {
    wildcard = true
    rest = text.slice(2)
    if (rest.includes('*')) return null
  }
  const bracketed = rest.startsWith('[')
  const split = splitPattern(rest)
  if (!split) return null
  const [host, portText] = split
  const ip = canonicalIP(host)
  if (bracketed && ip == null) return null
  let port0 = 80
  let port1 = 443
  if (portText !== '') {
    if (!/^[0-9]+$/.test(portText)) return null
    const port = Number(portText)
    if (!Number.isInteger(port) || port < 1 || port > 65535 || String(port) !== portText) return null
    port0 = port
    port1 = 0
  }
  let name: string
  if (ip != null) {
    if (wildcard) return null
    name = ip
  } else if (!validDNS(host)) {
    return null
  } else {
    name = host.toLowerCase()
  }
  return `${wildcard ? 'wild' : 'exact'} ${name} ${port0} ${port1}`
}

/** One message per bad line, then the 100-rule limit. Line numbers count blank lines. */
export function hostRuleIssues(text: string): string[] {
  const issues: string[] = []
  const seen = new Set<string>()
  let count = 0
  text.split('\n').forEach((line, index) => {
    const trimmed = trimHost(line)
    if (trimmed === '') return
    count += 1
    const number = index + 1
    if (new TextEncoder().encode(trimmed).length > 253) {
      issues.push(`第 ${number} 行：主机规则不能超过 253 个字符`)
      return
    }
    const key = ruleKey(trimmed)
    if (key == null) {
      issues.push(`第 ${number} 行：主机规则不合法`)
      return
    }
    if (seen.has(key)) {
      issues.push(`第 ${number} 行：主机规则重复`)
      return
    }
    seen.add(key)
  })
  if (count > 100) issues.push('主机规则最多 100 条')
  return issues
}
