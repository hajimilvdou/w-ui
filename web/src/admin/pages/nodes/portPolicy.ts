import { tr } from '../../../shared/language.ts'
import type { NodeSummary } from '../../types'
import type { ConfirmOptions } from '../../../shared/ConfirmDialog'

/** 全局开关和单机策略共用提示，明确说明作用范围和关闭后的手动操作。 */
export function portPrompt(enable: boolean, server?: string): ConfirmOptions {
  const scope = server === undefined
    ? tr('所有跟随系统设置的服务器', 'all servers using the system default')
    : tr('服务器「{0}」', 'server “{0}”', server)
  return enable ? {
    title: tr('开启自动放行？', 'Enable automatic port rules?'),
    message: tr('面板会为{0}上当前和今后启用的节点放行对外端口。如果只允许指定来源访问，请保留手动管理。', 'W-UI will open public ports for current and future nodes on {0}. Keep manual mode if access is restricted to specific sources.', scope),
    confirmLabel: tr('开启自动放行', 'Enable automatic rules'),
  } : {
    title: tr('关闭自动放行？', 'Turn off automatic port rules?'),
    message: tr('面板会撤回为{0}添加的放行规则，现有节点可能断开。请先在服务器防火墙中手动放行所需端口。以后新增或更改端口也需要自己放行。', 'W-UI will remove its rules on {0}. To avoid interrupting existing connections, allow the required ports in the server firewall first. You will also need to open any new or changed ports yourself.', scope),
    confirmLabel: tr('关闭自动放行', 'Turn off automatic rules'),
    danger: true,
  }
}

/** 切回跟随全局时，以全局实际值判断是否会撤回规则。 */
export function portModePrompt(node: NodeSummary, mode: string) {
  const enabled = mode === '' ? node.auto_firewall_default : mode === 'on'
  return enabled === node.auto_firewall ? null : portPrompt(enabled, node.name)
}
