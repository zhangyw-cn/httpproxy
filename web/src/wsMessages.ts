/** Full reloads advance the generation. Incremental loads keep it, so they cannot cancel an in-flight full reload. */
export function messageLoadGeneration(current: number, fullReload: boolean): number {
  return fullReload ? current + 1 : current
}

/** Seq passed as `after` for a ws.message event. An empty list uses 0 so the fetch stays incremental. */
export function messageEventAfter(messages: { seq: number }[]): number {
  return followUpAfter(messages)
}

/** Seq to pass as `after` once a full snapshot is applied. Empty lists use 0, and that fetch stays incremental. */
export function followUpAfter(messages: { seq: number }[]): number {
  let max = 0
  for (const message of messages) {
    if (message.seq > max) max = message.seq
  }
  return max
}

/** A reset page is already the whole ring, so replace it. A non-reset gap still refetches; otherwise append. */
export function followUpAction(reset: boolean, gap: boolean): 'replace' | 'refetch' | 'append' {
  if (reset) return 'replace'
  if (gap) return 'refetch'
  return 'append'
}

/** Append messages the current list does not already have, ordered by seq. */
export function appendMessages<T extends { seq: number }>(current: readonly T[], incoming: readonly T[]): T[] {
  const seen = new Set(current.map((message) => message.seq))
  const next = current.slice()
  for (const message of incoming) {
    if (seen.has(message.seq)) continue
    seen.add(message.seq)
    next.push(message)
  }
  next.sort((a, b) => a.seq - b.seq)
  return next
}

/** Keep a response only when the flow is unchanged and no newer full reload has started. */
export function messageLoadCurrent(
  requestGeneration: number,
  generation: number,
  requestFlowId: string,
  activeFlowId: string,
): boolean {
  return requestFlowId === activeFlowId && requestGeneration === generation
}

/** True when the retained list skips seq 1. `reset` alone does not mean history was dropped. */
export function showDropped(messages: { seq: number }[], reset: boolean): boolean {
  void reset
  if (messages.length === 0) return false
  let min = messages[0].seq
  for (const message of messages) {
    if (message.seq < min) min = message.seq
  }
  return min > 1
}

export function formatHex(bytes: Uint8Array): string {
  const parts: string[] = []
  for (const byte of bytes) parts.push(byte.toString(16).padStart(2, '0'))
  return parts.join(' ')
}

export function directionLabel(direction: string): string {
  if (direction === 'client') return '发送'
  if (direction === 'server') return '接收'
  return direction
}

export function opcodeLabel(opcode: string): string {
  switch (opcode) {
    case 'text':
      return '文本'
    case 'binary':
      return '二进制'
    case 'ping':
      return 'Ping'
    case 'pong':
      return 'Pong'
    default:
      return opcode
  }
}

export function displayDuration(
  flow: { websocket?: boolean; finished_at?: string; started_at: string; duration_ms: number },
  now: number,
): number {
  if (flow.websocket && !flow.finished_at) {
    const elapsed = now - Date.parse(flow.started_at)
    return elapsed < 0 ? 0 : elapsed
  }
  return flow.duration_ms
}

export function decodePayload(b64: string): Uint8Array {
  if (b64 === '') return new Uint8Array()
  const bin = atob(b64)
  return Uint8Array.from(bin, (c) => c.charCodeAt(0))
}
