/** Hint beside the CA download. Empty while capture is already recording. */
export function caHint(capture: boolean, mockActive: boolean): string {
  if (capture) return ''
  if (mockActive) return '命中 Mock 规则的 HTTPS 需要安装证书'
  return '抓包关闭时不需要安装证书'
}

/** Badge text for a flow whose mock rule ran. */
export function mockMark(mockRule: string | undefined): string {
  return mockRule ? 'Mock' : ''
}

/** Asked before a dirty mock editor is discarded. */
export const MOCK_DISCARD_CONFIRM = '未保存的修改会丢失，继续？'

/** True when navigation may continue. A dirty editor asks MOCK_DISCARD_CONFIRM. */
export function confirmMockLeave(dirty: boolean, ask: (message: string) => boolean): boolean {
  if (!dirty) return true
  return ask(MOCK_DISCARD_CONFIRM)
}
