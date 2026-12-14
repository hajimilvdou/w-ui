/** 批量交付时保留服务器返回的各客户端订阅地址。 */
export interface SubscriptionURLs {
  sub_url: string
  clash_url: string
  surge_url: string
  singbox_url: string
  base64_url: string
}

function encodeBase64UrlUTF8(value: string): string {
  let binary = ''
  for (const byte of new TextEncoder().encode(value)) binary += String.fromCharCode(byte)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

/** 向导和用户门户共用一套复制、扫码和唤起客户端的链接。 */
export function subscriptionLinks(source: SubscriptionURLs | string, name: string) {
  const plain = typeof source === 'string' ? {
    auto: source,
    clash: `${source}?t=clash`,
    surge: `${source}?t=surge`,
    singbox: `${source}?t=singbox`,
    base64: `${source}?t=base64`,
  } : {
    auto: source.sub_url,
    clash: source.clash_url,
    surge: source.surge_url,
    singbox: source.singbox_url,
    base64: source.base64_url,
  }

  // --- 小火箭扫码和唤起共用带备注的载荷，手动复制仍提供原始订阅地址 ---
  const label = name || 'Subscription'
  const remark = encodeURIComponent(label)
  const shadowrocket = `sub://${encodeBase64UrlUTF8(`${plain.base64}#${label}`)}`
  const clashConfig = `install-config?url=${encodeURIComponent(plain.clash)}&name=${remark}`
  return {
    plain,
    qr: { ...plain, base64: shadowrocket },
    deep: {
      shadowrocket: `shadowrocket://add/${shadowrocket}?remark=${remark}`,
      stash: `stash://${clashConfig}`,
      clash: `clash://${clashConfig}`,
      surge: `surge:///install-config?url=${encodeURIComponent(plain.surge)}`,
      singbox: `sing-box://import-remote-profile?url=${encodeURIComponent(plain.singbox)}#${remark}`,
      v2rayng: `v2rayng://install-config?url=${encodeURIComponent(plain.base64)}`,
    },
  }
}

export type ClientLinkKind = keyof ReturnType<typeof subscriptionLinks>['plain']
