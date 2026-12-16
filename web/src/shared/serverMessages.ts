import { english } from './language.ts'

// --- 只处理后端定义的提示文本。带名称的诊断和跳过原因只翻译末尾说明。 ---
const messages: Record<string, string> = {
  '用户流量超额已停用': 'User quota exhausted',
  '用户 7 天内到期': 'User expires within 7 days',
  '服务器配额预计提前用完': 'Server may run out of traffic early',
  '服务器配额已耗尽': 'Server quota exhausted',
  '服务器 Agent 离线': 'Server Agent offline',
  '账号已停用，请在用户管理启用': 'Account disabled. Enable it in Users.',
  '套餐已到期，请续期': 'The plan has expired. Renew it to continue.',
  '本期流量已用完，请调整额度或等待重置': 'Data allowance used up. Increase it or wait for the reset.',
  '订阅已关闭，已导入的配置仍可能可用': 'Subscription updates are disabled. Existing configurations may still work.',
  '套餐配置无效，请检查套餐及线路授权': 'Check the plan settings and authorized routes.',
  '单线流量已用完，请换线或调整套餐': 'Route allowance used up. Switch routes or change the plan.',
  '全站订阅已关闭，请联系主管理员检查订阅设置': 'Subscription delivery is off. Ask the owner to check the settings.',
}

const details = Object.entries({
  '本期配额已用完': 'has used its allowance for this cycle',
  '预计提前用完配额': 'may run out of data early',
  '仅监控，请启用代理服务': 'is in monitoring mode. Enable the proxy service',
  '离线，请检查 Agent': 'is offline. Check the Agent',
  '配置下发失败，请在服务器管理重新同步': 'failed to sync. Retry in Servers',
  '正在等待配置同步': 'is waiting to sync',
  '· 前置线路不可用': '· Upstream route unavailable',
  '· 此格式不支持该协议或传输方式': '· Unsupported protocol or transport for this format',
  '· 普通链接无法包含前置线路': '· Plain links cannot include an upstream route',
  '· 没有可用的入口地址': '· No entry address available',
})

export function serverMessage(text: string) {
  if (!english) return text
  if (Object.hasOwn(messages, text)) return messages[text]
  for (const [issue, translation] of details) {
    if (text.endsWith(' ' + issue)) return text.slice(0, -issue.length) + translation
  }
  return text
}
