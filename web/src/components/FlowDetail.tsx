import { useEffect, useMemo, useRef, useState } from 'react'
import { fetchWSMessages, subscribeFlowEvents } from '../api'
import { formatStarted, statusCell } from '../columns'
import { displayBody, headersCopyText, queryParams } from '../detailView'
import type { Flow, Header, WSMessage } from '../types'
import {
  appendMessages,
  decodePayload,
  directionLabel,
  followUpAction,
  followUpAfter,
  formatHex,
  messageEventAfter,
  messageLoadCurrent,
  messageLoadGeneration,
  opcodeLabel,
  showDropped,
} from '../wsMessages'
import { formatSize } from './FlowTable'

type Tab = 'headers' | 'request' | 'response' | 'messages'
type BodyMode = 'pretty' | 'raw'

const TAB_LABEL: Record<Tab, string> = {
  headers: '标头',
  request: '请求',
  response: '响应',
  messages: '消息',
}

interface Props {
  flow: Flow | null
  loading: boolean
  dock: 'bottom' | 'right'
  onToggleDock: () => void
}

function DockIcon({ edge }: { edge: 'right' | 'bottom' }) {
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
      <rect x="2" y="2" width="12" height="12" rx="1" />
      {edge === 'right' ? <path d="M10 2v12" strokeWidth="2.5" /> : <path d="M2 10h12" strokeWidth="2.5" />}
    </svg>
  )
}

function decodeBase64(b64?: string): string {
  if (!b64) return ''
  try {
    const bin = atob(b64)
    const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0))
    return new TextDecoder('utf-8').decode(bytes)
  } catch {
    return ''
  }
}

function payloadBytes(b64: string | null | undefined): Uint8Array {
  try {
    return decodePayload(b64 ?? '')
  } catch {
    return new Uint8Array()
  }
}

function isPlainText(message: WSMessage): boolean {
  return message.opcode === 'text' && !message.compressed
}

function utf8Text(bytes: Uint8Array): string {
  return new TextDecoder('utf-8').decode(bytes)
}

function firstLine(text: string): string {
  const idx = text.search(/\r\n|\n|\r/)
  return idx < 0 ? text : text.slice(0, idx)
}

function messageBody(message: WSMessage, mode: BodyMode): string {
  const bytes = payloadBytes(message.payload)
  if (isPlainText(message)) return displayBody(utf8Text(bytes), null, mode)
  return formatHex(bytes)
}

function hasGap(prevMax: number, incoming: { seq: number }[]): boolean {
  if (incoming.length === 0) return false
  const seqs = incoming.map((message) => message.seq).sort((a, b) => a - b)
  if (seqs[0] > prevMax + 1) return true
  for (let i = 1; i < seqs.length; i++) {
    if (seqs[i] > seqs[i - 1] + 1) return true
  }
  return false
}

function bySeq(list: WSMessage[]): WSMessage[] {
  return list.slice().sort((a, b) => a.seq - b.seq)
}

function HeaderList({ title, headers }: { title: string; headers: Header[] | null }) {
  const list = headers ?? []
  return (
    <section className="hdr-section">
      <h4>
        {title} <span className="muted">({list.length})</span>
      </h4>
      <dl className="hdr-list">
        {list.map((header, index) => (
          <div key={index} className="hdr-row">
            <dt>{header.name}:</dt>
            <dd>{header.value}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

function Body({ text, truncated, size }: { text: string; truncated: boolean; size: number }) {
  if (!text) return <div className="muted pad">{size > 0 ? '未捕获正文。' : '(无正文)'}</div>
  return (
    <>
      {truncated && (
        <div className="notice">
          正文已截断——仅保存有限预览；原始传输大小 {formatSize(size)}。
        </div>
      )}
      <pre className="body">{text}</pre>
    </>
  )
}

function MessageView({ message, mode }: { message: WSMessage; mode: BodyMode }) {
  const bytes = payloadBytes(message.payload)
  const text = isPlainText(message) ? displayBody(utf8Text(bytes), null, mode) : formatHex(bytes)
  return (
    <>
      {message.truncated ? (
        <div className="notice">
          正文已截断——仅保存有限预览；原始传输大小 {formatSize(message.size)}。
        </div>
      ) : null}
      {bytes.length === 0 ? <div className="muted pad">(空)</div> : <pre className="body">{text}</pre>}
    </>
  )
}

export default function FlowDetail({ flow, loading, dock, onToggleDock }: Props) {
  const [tab, setTab] = useState<Tab>('headers')
  const [mode, setMode] = useState<BodyMode>('pretty')
  const [copied, setCopied] = useState(false)
  const [copyError, setCopyError] = useState(false)
  const [messages, setMessages] = useState<WSMessage[]>([])
  const [pageReset, setPageReset] = useState(false)
  const [selectedSeq, setSelectedSeq] = useState<number | null>(null)
  const copyTimer = useRef<number | null>(null)
  const copyFeedbackToken = useRef(0)
  const messagesRef = useRef<WSMessage[]>([])
  const loadGen = useRef(0)
  const listRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
  const flowKey = flow?.websocket ? flow.id : ''
  const [trackedKey, setTrackedKey] = useState(flowKey)
  const activeKeyRef = useRef(flowKey)
  activeKeyRef.current = flowKey

  if (trackedKey !== flowKey) {
    setTrackedKey(flowKey)
    messagesRef.current = []
    setMessages([])
    setPageReset(false)
    setSelectedSeq(null)
    stickRef.current = true
  }
  if (tab === 'messages' && !flow?.websocket) setTab('headers')

  const clearCopyTimer = () => {
    if (copyTimer.current == null) return
    window.clearTimeout(copyTimer.current)
    copyTimer.current = null
  }

  useEffect(() => {
    return () => {
      copyFeedbackToken.current += 1
      clearCopyTimer()
    }
  }, [])

  useEffect(() => {
    copyFeedbackToken.current += 1
    setCopied(false)
    setCopyError(false)
    clearCopyTimer()
  }, [tab, selectedSeq])

  useEffect(() => {
    if (!flow?.websocket || !flow.id) return
    const id = flow.id
    const replaceMessages = (list: WSMessage[], reset: boolean) => {
      const next = bySeq(list)
      messagesRef.current = next
      setMessages(next)
      setPageReset(reset)
      setSelectedSeq((cur) => (cur != null && next.some((message) => message.seq === cur) ? cur : null))
    }
    const appendPage = (incoming: WSMessage[]) => {
      const next = appendMessages(messagesRef.current, incoming)
      if (next.length === messagesRef.current.length) return
      messagesRef.current = next
      setMessages(next)
      setSelectedSeq((cur) => (cur != null && next.some((message) => message.seq === cur) ? cur : null))
    }
    // Declared before the functions that call each other. Both run only after load() starts.
    let catchUp: (gen: number) => Promise<void>
    let refetchFull: () => Promise<void>
    catchUp = async (gen: number) => {
      const page = await fetchWSMessages(id, followUpAfter(messagesRef.current))
      if (!messageLoadCurrent(gen, loadGen.current, id, activeKeyRef.current)) return
      const incoming = page.messages
      const action = followUpAction(page.reset, hasGap(followUpAfter(messagesRef.current), incoming))
      if (action === 'refetch') {
        await refetchFull()
        return
      }
      if (action === 'replace') {
        replaceMessages(incoming, page.reset)
        return
      }
      appendPage(incoming)
    }
    refetchFull = async () => {
      const requestGen = messageLoadGeneration(loadGen.current, true)
      loadGen.current = requestGen
      const page = await fetchWSMessages(id)
      if (!messageLoadCurrent(requestGen, loadGen.current, id, activeKeyRef.current)) return
      replaceMessages(page.messages, page.reset)
      await catchUp(requestGen)
    }
    const load = (after?: number) => {
      const fullReload = after == null
      const my = messageLoadGeneration(loadGen.current, fullReload)
      loadGen.current = my
      void (async () => {
        try {
          const page = await fetchWSMessages(id, after)
          if (!messageLoadCurrent(my, loadGen.current, id, activeKeyRef.current)) return
          const incoming = page.messages
          const gap = after != null && !page.reset && hasGap(followUpAfter(messagesRef.current), incoming)
          if (gap) {
            await refetchFull()
            return
          }
          if (fullReload || page.reset) {
            replaceMessages(page.messages, page.reset)
            await catchUp(my)
            return
          }
          appendPage(incoming)
        } catch {
          /* keep the messages already shown */
        }
      })()
    }
    load()
    const stop = subscribeFlowEvents((ev) => {
      if (ev.flow_id !== id) return
      if (ev.type === 'ws.reset') {
        load()
        return
      }
      if (ev.type === 'ws.message') {
        load(messageEventAfter(messagesRef.current))
      }
    })
    return () => {
      loadGen.current = messageLoadGeneration(loadGen.current, true)
      stop()
    }
  }, [flow?.id, flow?.websocket])

  useEffect(() => {
    const el = listRef.current
    if (!el || !stickRef.current) return
    el.scrollTop = el.scrollHeight
  }, [messages, tab, flow?.id])

  const onListScroll = () => {
    const el = listRef.current
    if (!el) return
    stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight <= 8
  }

  const params = useMemo(() => (flow ? queryParams(flow.path) : []), [flow])
  const reqDecoded = useMemo(() => (flow ? decodeBase64(flow.req_body) : ''), [flow])
  const respDecoded = useMemo(
    () => (flow ? decodeBase64(flow.resp_body_decoded || flow.resp_body) : ''),
    [flow],
  )
  const reqText = useMemo(
    () => displayBody(reqDecoded, flow?.req_headers ?? null, mode),
    [reqDecoded, flow, mode],
  )
  const respText = useMemo(
    () => displayBody(respDecoded, flow?.resp_headers ?? null, mode),
    [respDecoded, flow, mode],
  )
  const status = flow ? statusCell(flow) : null
  const bodyText = tab === 'request' ? reqText : respText
  const selectedMessage = selectedSeq == null ? null : messages.find((message) => message.seq === selectedSeq) ?? null
  const plainSelected = selectedMessage != null && isPlainText(selectedMessage)
  const showBodyMode = tab === 'request' || tab === 'response' || (tab === 'messages' && plainSelected)
  const copyDisabled = !flow || (tab === 'messages' ? selectedMessage == null : tab !== 'headers' && bodyText === '')
  const tabs: Tab[] = flow?.websocket
    ? ['headers', 'request', 'response', 'messages']
    : ['headers', 'request', 'response']

  const onCopy = async () => {
    if (!flow || !status || copyDisabled) return
    const text =
      tab === 'headers'
        ? headersCopyText({
            url: `${flow.scheme}://${flow.host}${flow.path}`,
            method: flow.method,
            status: status.text,
            version: flow.http_version,
            client: flow.client_addr,
            error: flow.error,
            query: params,
            respHeaders: flow.resp_headers,
            reqHeaders: flow.req_headers,
          })
        : tab === 'messages' && selectedMessage
          ? messageBody(selectedMessage, mode)
          : bodyText
    copyFeedbackToken.current += 1
    const token = copyFeedbackToken.current
    const write = navigator.clipboard?.writeText
    if (!write) {
      if (token !== copyFeedbackToken.current) return
      setCopied(false)
      setCopyError(true)
      return
    }
    try {
      await write.call(navigator.clipboard, text)
      if (token !== copyFeedbackToken.current) return
      setCopyError(false)
      setCopied(true)
      clearCopyTimer()
      copyTimer.current = window.setTimeout(() => {
        setCopied(false)
        copyTimer.current = null
      }, 1500)
    } catch {
      if (token !== copyFeedbackToken.current) return
      clearCopyTimer()
      setCopied(false)
      setCopyError(true)
    }
  }

  const dockLabel = dock === 'bottom' ? '详情放到右侧' : '详情放到下方'

  return (
    <div className="detail">
      <div className="tabs">
        <div className="tabs-main">
          {tabs.map((item) => (
            <button key={item} className={`tab${tab === item ? ' active' : ''}`} onClick={() => setTab(item)}>
              {TAB_LABEL[item]}
            </button>
          ))}
        </div>
        <div className="tabs-actions">
          {showBodyMode ? (
            <>
              <button
                type="button"
                className={mode === 'pretty' ? 'btn seg-btn active' : 'btn seg-btn'}
                aria-pressed={mode === 'pretty'}
                onClick={() => setMode('pretty')}
              >
                美化
              </button>
              <button
                type="button"
                className={mode === 'raw' ? 'btn seg-btn active' : 'btn seg-btn'}
                aria-pressed={mode === 'raw'}
                onClick={() => setMode('raw')}
              >
                原始
              </button>
            </>
          ) : null}
          <button type="button" className="btn" disabled={copyDisabled} onClick={() => void onCopy()}>
            {copied ? '已复制' : '复制'}
          </button>
          {copyError ? <span className="copy-error">无法复制</span> : null}
          <button type="button" className="btn btn-icon" title={dockLabel} aria-label={dockLabel} onClick={onToggleDock}>
            <DockIcon edge={dock === 'bottom' ? 'right' : 'bottom'} />
          </button>
        </div>
      </div>
      <div className={tab === 'messages' ? 'detail-body messages-body' : 'detail-body'}>
        {!flow ? (
          <div className="muted pad">{loading ? '加载中…' : '选择一条请求以查看详情。'}</div>
        ) : tab === 'headers' ? (
          <>
            <section className="hdr-section">
              <h4>常规</h4>
              <dl className="hdr-list">
                <div className="hdr-row"><dt>请求 URL：</dt><dd>{`${flow.scheme}://${flow.host}${flow.path}`}</dd></div>
                <div className="hdr-row"><dt>请求方法：</dt><dd>{flow.method}</dd></div>
                <div className="hdr-row">
                  <dt>状态码：</dt>
                  <dd className={status?.statusClass}>{status?.text}</dd>
                </div>
                <div className="hdr-row"><dt>协议：</dt><dd>{flow.http_version}</dd></div>
                <div className="hdr-row"><dt>远程地址：</dt><dd>{flow.client_addr}</dd></div>
                {flow.mock_rule ? (
                  <>
                    <div className="hdr-row"><dt>Mock 配置：</dt><dd>{flow.mock_profile ?? ''}</dd></div>
                    <div className="hdr-row"><dt>命中规则：</dt><dd>{flow.mock_rule}</dd></div>
                  </>
                ) : null}
                {flow.error && (
                  <div className="hdr-row err"><dt>错误：</dt><dd>{flow.error}</dd></div>
                )}
              </dl>
            </section>
            {flow.mock_upstream ? (
              <section className="hdr-section">
                <h4>发给上游</h4>
                <dl className="hdr-list">
                  <div className="hdr-row"><dt>方法：</dt><dd>{flow.mock_upstream.method}</dd></div>
                  <div className="hdr-row"><dt>路径：</dt><dd>{flow.mock_upstream.path}</dd></div>
                  {(flow.mock_upstream.headers ?? []).map((header, index) => (
                    <div key={index} className="hdr-row">
                      <dt>{header.name}:</dt>
                      <dd>{header.value === '' ? '(删除)' : header.value}</dd>
                    </div>
                  ))}
                  <div className="hdr-row"><dt>上游状态码：</dt><dd>{flow.mock_upstream.status_code}</dd></div>
                </dl>
              </section>
            ) : null}
            {flow.upstream_addr ? (
              <section className="hdr-section">
                <h4>上游</h4>
                <dl className="hdr-list">
                  <div className="hdr-row"><dt>目标：</dt><dd>{`${flow.scheme}://${flow.host}`}</dd></div>
                  <div className="hdr-row"><dt>实际拨号：</dt><dd>{flow.upstream_addr}</dd></div>
                  <div className="hdr-row"><dt>Hosts 配置：</dt><dd>{flow.hosts_profile}</dd></div>
                </dl>
              </section>
            ) : null}
            <section className="hdr-section">
              <h4>查询参数</h4>
              {params.length === 0 ? (
                <div className="hdr-list muted">(无)</div>
              ) : (
                <dl className="hdr-list">
                  {params.map((item, index) => (
                    <div key={index} className="hdr-row">
                      <dt>{item.name}:</dt>
                      <dd>{item.value}</dd>
                    </div>
                  ))}
                </dl>
              )}
            </section>
            <HeaderList title="响应标头" headers={flow.resp_headers} />
            <HeaderList title="请求标头" headers={flow.req_headers} />
          </>
        ) : tab === 'request' ? (
          <Body text={reqText} truncated={flow.req_truncated} size={flow.req_size} />
        ) : tab === 'response' ? (
          <Body text={respText} truncated={flow.resp_truncated} size={flow.resp_size} />
        ) : tab === 'messages' && flow.websocket ? (
          <div className="ws-pane">
            <div className="ws-list" ref={listRef} onScroll={onListScroll}>
              <div className="ws-corner">{flow.finished_at ? '已结束' : '连接中'}</div>
              {showDropped(messages, pageReset) ? <div className="notice">更早的消息已丢弃</div> : null}
              {messages.length === 0 ? (
                <div className="muted pad">尚无消息</div>
              ) : (
                messages.map((message) => {
                  const preview = isPlainText(message) ? firstLine(utf8Text(payloadBytes(message.payload))) : ''
                  const selected = message.seq === selectedSeq
                  return (
                    <button
                      key={message.seq}
                      type="button"
                      className={selected ? 'ws-row selected' : 'ws-row'}
                      aria-pressed={selected}
                      onClick={() => setSelectedSeq(message.seq)}
                    >
                      <span>{directionLabel(message.direction)}</span>
                      <span>{opcodeLabel(message.opcode)}</span>
                      <span className="ws-size">{formatSize(message.size)}</span>
                      <span className="ws-time">{formatStarted(message.time)}</span>
                      <span className="ws-preview">{preview}</span>
                    </button>
                  )
                })
              )}
            </div>
            <div className="ws-payload">
              {selectedMessage ? <MessageView message={selectedMessage} mode={mode} /> : null}
            </div>
          </div>
        ) : null}
      </div>
    </div>
  )
}
