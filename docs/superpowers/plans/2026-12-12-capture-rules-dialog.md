# Capture Rules Dialog Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在抓包页用居中大对话框编辑抓包规则，并把顶栏「规则」按钮与过滤条上的规则图标合成一个入口。

**Architecture:** 域名校验和「有没有未保存修改」是 `web/src/capture.ts` 里的纯函数，用现有的 `node:test` 锁住。入口仍在顶栏最右侧：`RulesMark` 变成滑块图标加「规则」文字，悬停摘要不变。点击后 `CaptureRules` 渲染成固定定位的模态，保存仍走 `PUT /api/capture/rules`。

**Tech Stack:** React 19、TypeScript、Vite、一份手写 `web/src/styles.css`。不新增依赖。纯逻辑用 Node 内置 `node:test` 和 `--experimental-strip-types`。`web/tsconfig.json` 只包含 `src`，`npm run build` 会类型检查 `src` 并写出 `internal/ui/dist`。

## Global Constraints

- 不改主机匹配、空规则、未抓 HTTPS 的语义，不改 `PUT /api/capture/rules`，不改 Go，不改 README。
- 「规则」按钮留在顶栏最右侧的 `.capture-toolbar-actions` 里。过滤条上不再有规则图标。
- 按钮里是现有 16px 滑块图标和文字「规则」，图标 `aria-hidden`，可访问名称是可见文字「规则」。`aria-haspopup="dialog"`。对话框关闭时 `aria-expanded="false"`，打开时为 `true`。图标与文字间距 6px，按钮沿用 `.btn`（高 24px）。
- 主机非空、空规则为「不抓」，或未抓 HTTPS 为「隧道」时，图标和文字都用 `--accent`。三项都是默认值、配置尚未返回或读取失败时，用普通按钮的 `--text`。抓包暂停不改变颜色。
- 悬停或焦点在按钮上时，摘要从按钮右缘向下展开，文案与 `rulesMark()` 相同。浮层沿用 `.rules-pop`（`right: 0`，`max-width: 360px`，`max-height: 240px`），挂在 `.rules-menu` 上。按钮禁用时，悬停外层仍能看摘要。对话框打开时不显示摘要。
- 配置尚未返回或读取失败时，点击不打开对话框，悬停分别显示「正在读取配置」和「无法读取配置」。另一项配置正在写入时，按钮不可点。
- 面板宽 `min(720px, calc(100vw - 48px))`，高 `min(560px, calc(100vh - 48px))`。遮罩 `position: fixed; inset: 0; z-index: 30`，背景 `rgba(0, 0, 0, 0.45)`，盖住整个页面。面板背景 `--bg`，边框 `--border`，圆角 6px，内边距 16px 20px。不使用传送门。
- 面板是 `role="dialog"`、`aria-modal="true"`、`aria-label="抓包规则"`。点遮罩等于点「关闭」，监听 `click`，不用 `mousedown`。按下时就卸掉遮罩的话，随后的 `click` 会落到下面的按钮上。点面板不关闭。
- 打开时焦点进入域名框。Tab 和 Shift+Tab 在对话框内循环，顺序是分段按钮、域名框、有则包括「放弃修改」、「保存」、「关闭」。关闭后焦点回到「规则」按钮。
- 正在保存时，Esc、遮罩、「关闭」和「放弃修改」都不响应，表单控件保持禁用。
- 说明用 `--text-muted`。空规则：「域名列表为空时生效。抓全部，或什么都不抓。」未抓 HTTPS：「这次不记录的 HTTPS 继续解密，或改为隧道。隧道不签发证书。」抓包域名：「一行一条，例如 example.com、*.example.com、example.com:8443。不写端口只匹配 80 和 443。*.example.com 不匹配 example.com。最多 100 条。」
- 抓包关闭时仍显示「抓包关闭时以上规则不生效」（`.rules-note`）。三项仍可编辑、仍可保存。「保存后立即生效」留在底栏左侧，颜色仍是 `--warn`。
- 条数是去掉空行并去掉首尾空白后的行数，格式 `12 / 100`。超过 100 时用 `--danger`。域名框 `font-family: var(--mono)`，`resize: none`，`min-height: 160px`，在框内滚动。占位文本三行：`example.com`、`*.example.com`、`example.com:8443`。Enter 换行，不提交。
- 问题列表紧跟域名框，颜色 `--danger`，没有问题时不占位。标题和底栏固定，中间区域滚动。
- `export function hostRuleIssues(text: string): string[]`。按 `\n` 拆行，行号从 1 开始，空行也占行号。空行跳过。每行最多一条问题，顺序是：UTF-8 字节长于 253 → `第 N 行：主机规则不能超过 253 个字符`；解析失败 → `第 N 行：主机规则不合法`；比较键已出现 → `第 N 行：主机规则重复`。非空行超过 100 时再追加「主机规则最多 100 条」。
- 比较键与 Go `parseRule` 相同：`exact` 或 `wild`，空格，主机，两个端口整数。DNS 忽略大小写。IP 使用与 `net.IP.String()` 相同的字符串，因此 `[::1]` 与 `[0:0:0:0:0:0:0:1]` 重复，`[::ffff:127.0.0.1]` 与 `127.0.0.1` 也重复。没写端口的键带 `80 443`，写了端口的键带 `端口 0`。`example.com` 与 `example.com:443` 不重复。非法行不进入比较键。
- 未加括号且含有多个冒号的地址不合法。`[::1]` 与 `[0:0:0:0:0:0:0:1]` 重复；规则文本里没加括号的 `0:0:0:0:0:0:0:1` 报「主机规则不合法」。
- 行修剪用 JavaScript `trim`，并额外去掉 U+0085（NEL）。NEL 和其它空白叠在两端时都去掉。`hostRuleIssues` 和 `captureRulesPayload` 共用这套修剪。U+FEFF 仍由 `trim` 去掉，不留在请求里。
- 有任一问题时「保存」不可点。服务端拒绝时对话框不关闭，草稿保留，底栏下显示接口返回的 `error`（`.settings-error`）。草稿再改变时清掉这条错误。
- 是否修改过，用 `captureRulesPayload` 的三项和 `snapshot.file` 比较。空行和首尾空白不算修改。大小写和顺序算修改。
- 没有修改时，Esc、遮罩和「关闭」直接关闭。有修改时这三处只显示「放弃修改」，再按一次仍然不关闭。只有「放弃修改」丢弃并关闭。草稿变回与快照一致时，「放弃修改」隐藏。`beginWrite` 返回 false 时不提交、不关闭。成功时先 `endWrite`，再关闭，这样焦点回到的按钮已经可点。
- 对话框打开后不跟着外部快照改写三项。关闭即卸载。
- 不新增运行时依赖，不新增浏览器自动化测试。

---

## File Structure

- `web/src/capture.ts`：`hostRuleIssues` 与 `captureRulesDirty`。其余导出不变。
- `web/capture.test.ts`：上面两个函数的断言。
- `web/src/components/RulesMark.tsx`：顶栏按钮和悬停摘要。不负责对话框。
- `web/src/components/CapturePane.tsx`：把 `RulesMark` 放到顶栏右侧，持有开关状态，关闭后把焦点还回按钮。
- `web/src/components/CaptureRules.tsx`：模态表单、校验展示、保存和放弃。
- `web/src/styles.css`：按钮强调色、摘要在对话框打开时隐藏、模态布局。删掉旧的小浮层定位。
- `internal/ui/dist`：任务 2 和任务 3 执行 `npm run build` 后一并提交。界面是嵌进二进制的。

任务 1 不改界面，也不重写 `internal/ui/dist`。

---

### Task 1: 域名校验与未保存判断

**Files:**
- Modify: `web/src/capture.ts`
- Test: `web/capture.test.ts`

**Interfaces:**
- Consumes: 现有 `captureRulesPayload`
- Produces:
  - `export function hostRuleIssues(text: string): string[]`
  - `export function captureRulesDirty(file: Pick<ConfigValues, 'capture_empty' | 'capture_https' | 'capture_hosts'>, empty: 'all' | 'none', httpsMode: 'decrypt' | 'tunnel', hostsText: string): boolean`

- [ ] **Step 1: Write the failing test**

在 `web/capture.test.ts` 的 import 里加上 `captureRulesDirty, hostRuleIssues`。文件末尾追加：

```ts
describe('hostRuleIssues', () => {
  it('accepts empty text and blank lines', () => {
    assert.deepEqual(hostRuleIssues(''), [])
    assert.deepEqual(hostRuleIssues(' \n\t\n'), [])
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
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `cd web && npm test`

Expected: FAIL. `capture.test.ts` 不能从 `./src/capture.ts` 导入 `hostRuleIssues`。其余测试文件仍通过。

- [ ] **Step 3: Write the minimal implementation**

把下面的代码追加到 `web/src/capture.ts` 末尾。不要改 `splitHosts`、`rulesMark`、`captureActionLabel`、`captureRulesPayload`。

```ts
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
```

- [ ] **Step 4: Run the tests and the typecheck**

Run: `cd web && npm test && npx tsc -b --pretty false`

Expected: 全部通过，退出码 0。`tsc -b` 不写 `internal/ui/dist`。

- [ ] **Step 5: Commit**

```bash
git add web/src/capture.ts web/capture.test.ts
git commit -m "$(cat <<'EOF'
feat: check capture host rules before save

The dialog needs the same duplicate and syntax answers as the proxy, including which line failed, without a round trip.
EOF
)"
```

---

### Task 2: 合并顶栏规则按钮和图标

**Files:**
- Modify: `web/src/components/RulesMark.tsx`
- Modify: `web/src/components/CapturePane.tsx`
- Modify: `web/src/styles.css`
- Build: `internal/ui/dist`

**Interfaces:**
- Consumes: `rulesMark(file, failed)`，现有 `CaptureRules` 浮层（这一任务先留着）
- Produces: `RulesMark` 默认导出，`forwardRef` 到 `<button>`。Props 是 `{ file: ConfigValues | null, failed: boolean, writeLocked: boolean, open: boolean, onOpen: () => void }`

这一任务做完时，点击仍打开现在的小浮层。大对话框是任务 3。

- [ ] **Step 1: Replace RulesMark**

用下面的文件覆盖 `web/src/components/RulesMark.tsx`：

```tsx
import { forwardRef, useId } from 'react'
import { rulesMark } from '../capture'
import type { ConfigValues } from '../types'

interface Props {
  file: ConfigValues | null
  failed: boolean
  writeLocked: boolean
  open: boolean
  onOpen: () => void
}

const RulesMark = forwardRef<HTMLButtonElement, Props>(function RulesMark(
  { file, failed, writeLocked, open, onOpen },
  ref,
) {
  const mark = rulesMark(file, failed)
  const popoverId = useId()
  return (
    <>
      <button
        ref={ref}
        type="button"
        className="btn rules-trigger"
        disabled={writeLocked}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-describedby={popoverId}
        onClick={() => {
          if (file == null) return
          onOpen()
        }}
      >
        <svg
          width="16"
          height="16"
          viewBox="0 0 16 16"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          aria-hidden="true"
        >
          <path d="M2 4h12" />
          <path d="M2 8h12" />
          <path d="M2 12h12" />
          <circle cx="6" cy="4" r="1.6" fill="var(--bg)" />
          <circle cx="11" cy="8" r="1.6" fill="var(--bg)" />
          <circle cx="5" cy="12" r="1.6" fill="var(--bg)" />
        </svg>
        规则
      </button>
      <div id={popoverId} className="rules-pop" role="tooltip">
        {mark.lines.map((line, index) => (
          <div key={index}>{line}</div>
        ))}
      </div>
    </>
  )
})

export default RulesMark
```

- [ ] **Step 2: Move it to the toolbar**

`web/src/components/CapturePane.tsx` 增加导入：

```tsx
import { useRef, useState } from 'react'
import { captureActionLabel, rulesMark } from '../capture'
```

在 `CapturePane` 函数体内、`const capture = ...` 后面增加：

```tsx
  const rulesButtonRef = useRef<HTMLButtonElement>(null)
  const mark = rulesMark(snapshot?.file ?? null, loadError)
  const menuClass = ['rules-menu', mark.active ? 'active' : '', rulesOpen ? 'rules-open' : ''].filter(Boolean).join(' ')
```

顶栏右侧整段换成：

```tsx
        <div className="capture-toolbar-actions">
          <div className={menuClass}>
            <RulesMark
              ref={rulesButtonRef}
              file={snapshot?.file ?? null}
              failed={loadError}
              writeLocked={captureBusy}
              open={rulesOpen}
              onOpen={() => {
                if (snapshot != null) setRulesOpen(true)
              }}
            />
            {rulesOpen && snapshot ? (
              <CaptureRules
                snapshot={snapshot}
                writeLocked={captureBusy}
                beginWrite={beginWrite}
                endWrite={endWrite}
                onSaved={onSaved}
                onClose={() => setRulesOpen(false)}
              />
            ) : null}
          </div>
        </div>
```

删掉原来单独的「规则」`<button>`。过滤条改成只剩过滤和列选择：

```tsx
      <div className="filterbar">
        <div className="filterbar-main">
          <FilterBar filters={filters} onChange={onFilters} />
        </div>
        <ColumnPicker visible={visible} onChange={onVisible} />
      </div>
```

`rulesButtonRef` 这一任务先接到按钮上，任务 3 才用它收回焦点。

- [ ] **Step 3: Point the summary styles at the merged button**

在 `web/src/styles.css` 里，用下面这一段替换从 `.capture-toolbar-actions` 到 `.rules:focus-within .rules-pop { display: block; }` 为止的全部规则，包含原来的 `.rules`、`.rules-btn` 和 `.rules-pop`。替换后只保留这一份 `.rules-pop`。`.rules-editor` 这一任务不要动。

```css
.capture-toolbar-actions { display: flex; align-items: center; gap: 8px; margin-left: auto; }
.rules-menu { position: relative; }
.rules-trigger { gap: 6px; }
.rules-menu.active .rules-trigger { color: var(--accent); }
.rules-pop {
  display: none;
  position: absolute; top: 100%; right: 0; z-index: 3;
  max-width: 360px; max-height: 240px; overflow: auto;
  padding: 6px 8px;
  background: var(--bg); color: var(--text);
  border: 1px solid var(--border); border-radius: 6px;
  font-family: var(--mono); font-size: 11px; line-height: 16px;
}
.rules-pop div { white-space: nowrap; }
.rules-menu:hover .rules-pop,
.rules-menu:focus-within .rules-pop { display: block; }
.rules-menu.rules-open .rules-pop { display: none; }
```

`.rules-editor` 及其子选择器这一任务保留，小浮层还要用。替换范围里不要剩第二份 `.rules-pop`。

- [ ] **Step 4: Build**

Run: `cd web && npm test && npm run build`

Expected: 测试通过。Vite 更新 `internal/ui/dist`。

- [ ] **Step 5: Check the entry by hand**

- 过滤条没有规则图标。
- 顶栏最右侧是滑块图标加「规则」，位置仍靠右。
- 主机非空、空规则为「不抓」，或未抓 HTTPS 为「隧道」时，图标和文字是强调色。抓包暂停不改变颜色。
- 悬停仍列出当前规则。点击仍打开原来的小浮层；浮层打开时摘要消失。
- 配置还没返回时，点击不打开浮层，悬停是「正在读取配置」。

- [ ] **Step 6: Commit**

```bash
git add web/src/components/RulesMark.tsx web/src/components/CapturePane.tsx web/src/styles.css internal/ui/dist
git commit -m "$(cat <<'EOF'
feat: merge the capture rules button and status icon

The filter bar icon and the toolbar button were two ways to look at the same rules. One control on the right can show the summary and open the editor.
EOF
)"
```

---

### Task 3: 居中规则对话框

**Files:**
- Modify: `web/src/components/CaptureRules.tsx`
- Modify: `web/src/components/CapturePane.tsx`
- Modify: `web/src/styles.css`
- Build: `internal/ui/dist`

**Interfaces:**
- Consumes: `hostRuleIssues(text)`、`captureRulesDirty(file, empty, httpsMode, hostsText)`、`captureRulesPayload`、`putCaptureRules`、任务 2 的 `RulesMark` 和 `rulesButtonRef`
- Produces: `CaptureRules` 仍是默认导出，props 与现在相同：`snapshot`、`writeLocked`、`beginWrite`、`endWrite`、`onSaved`、`onClose`

- [ ] **Step 1: Replace CaptureRules with the modal**

用下面的文件覆盖 `web/src/components/CaptureRules.tsx`：

```tsx
import { useEffect, useId, useRef, useState, type FormEvent, type MouseEvent } from 'react'
import { putCaptureRules } from '../api'
import { captureRulesDirty, captureRulesPayload, hostRuleIssues } from '../capture'
import type { ConfigSnapshot } from '../types'

interface Props {
  snapshot: ConfigSnapshot
  writeLocked: boolean
  beginWrite: () => boolean
  endWrite: () => void
  onSaved: (snapshot: ConfigSnapshot) => void
  onClose: () => void
}

/** Modal editor for the three capture rules; saves through PUT /api/capture/rules. */
export default function CaptureRules({ snapshot, writeLocked, beginWrite, endWrite, onSaved, onClose }: Props) {
  const [empty, setEmpty] = useState<'all' | 'none'>(snapshot.file.capture_empty)
  const [httpsMode, setHttpsMode] = useState<'decrypt' | 'tunnel'>(snapshot.file.capture_https)
  const [hostsText, setHostsText] = useState(snapshot.file.capture_hosts.join('\n'))
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState('')
  const [discardArmed, setDiscardArmed] = useState(false)
  const hostsId = useId()
  const hostsRef = useRef<HTMLTextAreaElement>(null)
  const dialogRef = useRef<HTMLFormElement>(null)
  const locked = saving || writeLocked
  const issues = hostRuleIssues(hostsText)
  const count = captureRulesPayload(empty, httpsMode, hostsText).capture_hosts.length
  const dirty = captureRulesDirty(snapshot.file, empty, httpsMode, hostsText)

  const requestClose = () => {
    if (locked) return
    if (dirty) {
      setDiscardArmed(true)
      return
    }
    onClose()
  }
  const requestCloseRef = useRef(requestClose)
  requestCloseRef.current = requestClose

  useEffect(() => {
    if (!dirty) setDiscardArmed(false)
  }, [dirty])

  useEffect(() => {
    hostsRef.current?.focus()
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        requestCloseRef.current()
        return
      }
      if (event.key !== 'Tab') return
      const root = dialogRef.current
      if (!root) return
      const items = [...root.querySelectorAll<HTMLElement>('button:not([disabled]), textarea:not([disabled])')]
      if (items.length === 0) return
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      if (event.shiftKey && (active === first || !root.contains(active))) {
        event.preventDefault()
        last?.focus()
      } else if (!event.shiftKey && (active === last || !root.contains(active))) {
        event.preventDefault()
        first?.focus()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [])

  const editEmpty = (value: 'all' | 'none') => {
    setEmpty(value)
    setSaveError('')
  }
  const editHttps = (value: 'decrypt' | 'tunnel') => {
    setHttpsMode(value)
    setSaveError('')
  }
  const editHosts = (value: string) => {
    setHostsText(value)
    setSaveError('')
  }

  const onSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (saving || issues.length > 0 || !beginWrite()) return
    setSaving(true)
    setSaveError('')
    try {
      const next = await putCaptureRules(captureRulesPayload(empty, httpsMode, hostsText))
      onSaved(next)
      endWrite()
      setSaving(false)
      onClose()
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : '无法写入配置')
      endWrite()
      setSaving(false)
    }
  }

  const onBackdrop = (event: MouseEvent<HTMLDivElement>) => {
    if (event.target === event.currentTarget) requestClose()
  }

  return (
    <div className="rules-modal" onClick={onBackdrop}>
      <form
        ref={dialogRef}
        className="rules-dialog"
        role="dialog"
        aria-modal="true"
        aria-label="抓包规则"
        onSubmit={(event) => void onSubmit(event)}
      >
        <h2>抓包规则</h2>
        <div className="rules-dialog-body">
          <div className="settings-row">
            <span className="settings-label">空规则</span>
            <button type="button" className={empty === 'all' ? 'btn seg-btn active' : 'btn seg-btn'} disabled={locked} onClick={() => editEmpty('all')}>抓全部</button>
            <button type="button" className={empty === 'none' ? 'btn seg-btn active' : 'btn seg-btn'} disabled={locked} onClick={() => editEmpty('none')}>不抓</button>
          </div>
          <p className="rules-help">域名列表为空时生效。抓全部，或什么都不抓。</p>
          <div className="settings-row">
            <span className="settings-label">未抓 HTTPS</span>
            <button type="button" className={httpsMode === 'decrypt' ? 'btn seg-btn active' : 'btn seg-btn'} disabled={locked} onClick={() => editHttps('decrypt')}>解密</button>
            <button type="button" className={httpsMode === 'tunnel' ? 'btn seg-btn active' : 'btn seg-btn'} disabled={locked} onClick={() => editHttps('tunnel')}>隧道</button>
          </div>
          <p className="rules-help">这次不记录的 HTTPS 继续解密，或改为隧道。隧道不签发证书。</p>
          <div className="rules-hosts-head">
            <label htmlFor={hostsId}>抓包域名</label>
            <span className={count > 100 ? 'rules-count over' : 'rules-count'}>{count} / 100</span>
          </div>
          <textarea
            ref={hostsRef}
            id={hostsId}
            className="input rules-hosts"
            disabled={locked}
            value={hostsText}
            placeholder={'example.com\n*.example.com\nexample.com:8443'}
            onChange={(event) => editHosts(event.target.value)}
          />
          {issues.length > 0 ? (
            <ul className="rules-issues">
              {issues.map((issue) => <li key={issue}>{issue}</li>)}
            </ul>
          ) : null}
          <p className="rules-help">一行一条，例如 example.com、*.example.com、example.com:8443。不写端口只匹配 80 和 443。*.example.com 不匹配 example.com。最多 100 条。</p>
          {snapshot.file.capture ? null : <p className="rules-note">抓包关闭时以上规则不生效</p>}
        </div>
        <div className="rules-dialog-foot">
          <span className="settings-note">保存后立即生效</span>
          <div className="rules-dialog-actions">
            {discardArmed ? <button className="btn" type="button" disabled={locked} onClick={onClose}>放弃修改</button> : null}
            <button className="btn" type="submit" disabled={locked || issues.length > 0}>保存</button>
            <button className="btn" type="button" disabled={locked} onClick={requestClose}>关闭</button>
          </div>
        </div>
        {saveError ? <p className="settings-error">{saveError}</p> : null}
      </form>
    </div>
  )
}
```

成功路径必须先 `endWrite()` 再 `onClose()`。`endWrite` 把顶栏按钮从禁用里放出来，随后的关闭才能把焦点放回去。失败路径也要 `endWrite()`，但不调用 `onClose()`。

- [ ] **Step 2: Render the modal outside the menu and restore focus**

`CapturePane.tsx` 的导入改为：

```tsx
import { useEffect, useRef, useState } from 'react'
```

在 `rulesButtonRef` 后面增加：

```tsx
  const rulesWereOpen = useRef(false)
  useEffect(() => {
    if (rulesOpen) {
      rulesWereOpen.current = true
      return
    }
    if (!rulesWereOpen.current) return
    rulesWereOpen.current = false
    rulesButtonRef.current?.focus()
  }, [rulesOpen])
```

`.rules-menu` 里面只留 `RulesMark`。把 `CaptureRules` 挪到 `.capture` 的末尾，作为 `</main>` 后面的兄弟节点，这样固定定位的遮罩盖住活动栏，而不是被菜单的定位包含：

```tsx
      </main>
      {rulesOpen && snapshot ? (
        <CaptureRules
          snapshot={snapshot}
          writeLocked={captureBusy}
          beginWrite={beginWrite}
          endWrite={endWrite}
          onSaved={onSaved}
          onClose={() => setRulesOpen(false)}
        />
      ) : null}
    </div>
```

- [ ] **Step 3: Replace the popover editor styles**

删掉 `.rules-editor` 及其子选择器（`h2`、`.settings-row`、`.settings-label`、`.rules-editor-hosts`、`.input.rules-hosts`）。在 `.toolbar-error` 后面加上：

```css
.rules-modal {
  position: fixed; inset: 0; z-index: 30;
  display: flex; align-items: center; justify-content: center;
  background: rgba(0, 0, 0, 0.45);
  padding: 24px;
}
.rules-dialog {
  display: flex; flex-direction: column;
  width: min(720px, calc(100vw - 48px));
  height: min(560px, calc(100vh - 48px));
  padding: 16px 20px;
  background: var(--bg); color: var(--text);
  border: 1px solid var(--border); border-radius: 6px;
}
.rules-dialog h2 { margin: 0 0 8px; font-size: 13px; font-weight: 600; flex: none; }
.rules-dialog-body {
  flex: 1; min-height: 0; display: flex; flex-direction: column;
  overflow: auto;
}
.rules-help { margin: 0 0 8px; color: var(--text-muted); font-size: 12px; flex: none; }
.rules-hosts-head {
  display: flex; align-items: center; justify-content: space-between;
  margin-bottom: 4px; flex: none;
}
.rules-count { color: var(--text-muted); }
.rules-count.over { color: var(--danger); }
.rules-dialog .input.rules-hosts {
  flex: 1 1 auto; min-height: 160px; width: 100%; height: auto;
  padding: 4px 8px; line-height: 18px; resize: none;
  font-family: var(--mono);
}
.rules-issues {
  margin: 6px 0; padding: 0; list-style: none;
  color: var(--danger); flex: none;
}
.rules-issues li { padding: 1px 0; }
.rules-dialog-foot {
  flex: none; display: flex; align-items: center; gap: 8px;
  margin-top: 8px;
}
.rules-dialog-actions { display: flex; gap: 8px; margin-left: auto; }
.rules-note { margin: 6px 0; color: var(--warn); }
```

`.rules-note` 如果已经存在，保留这一份即可，不要留两条。

- [ ] **Step 4: Build**

Run: `cd web && npm test && npm run build`

Expected: 测试通过。Vite 更新 `internal/ui/dist`。`noUnusedLocals` 不允许留下未使用的 `rulesButtonRef`；任务 2 已经把它接上，这一任务的 effect 使用它。

- [ ] **Step 5: Check the dialog by hand**

- 点击「规则」打开约 720×560 的居中对话框，遮罩盖住活动栏。摘要收起。
- 域名框高于原来的三行，右上角有 `n / 100`。三项说明与规格第 5 节的三句原文一致。
- 输入 `*` 后「保存」不可点，并显示「第 1 行：主机规则不合法」。改回合法文本后可以保存。
- 没有修改时，Esc、点击遮罩和「关闭」直接关闭，焦点回到「规则」按钮。
- 改过之后，这三处都不关闭，出现「放弃修改」。再按 Esc 仍然不关闭。点「放弃修改」才关闭。
- 把草稿改回原样后，「放弃修改」消失。
- 抓包关闭时仍显示「抓包关闭时以上规则不生效」，三项仍能保存。
- 保存成功后对话框关闭，焦点在「规则」按钮上。

- [ ] **Step 6: Commit**

```bash
git add web/src/components/CaptureRules.tsx web/src/components/CapturePane.tsx web/src/styles.css internal/ui/dist
git commit -m "$(cat <<'EOF'
feat: edit capture rules in a centered dialog

The old popover was too small for a long host list, and invalid lines were only reported after a failed save.
EOF
)"
```
