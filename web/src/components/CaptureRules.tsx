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
  const wasLocked = useRef(false)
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
      if (items.length === 0) {
        event.preventDefault()
        root.focus()
        return
      }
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

  useEffect(() => {
    if (locked) {
      dialogRef.current?.focus()
    } else if (wasLocked.current) {
      hostsRef.current?.focus()
    }
    wasLocked.current = locked
  }, [locked])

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
    <div className="rules-modal" onMouseDown={onBackdrop}>
      <form
        ref={dialogRef}
        className="rules-dialog"
        role="dialog"
        aria-modal="true"
        aria-label="抓包规则"
        tabIndex={-1}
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
