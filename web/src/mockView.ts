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
