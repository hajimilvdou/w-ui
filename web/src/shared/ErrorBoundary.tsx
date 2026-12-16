import { tr } from './language.ts'
import React from 'react'

interface ErrorBoundaryState {
  hasError: boolean
  message: string
  isChunkError: boolean
}

function detectChunkLoadError(msg: string): boolean {
  const low = msg.toLowerCase()
  return (
    low.includes('failed to fetch dynamically imported module') ||
    low.includes('importing a module script failed') ||
    low.includes('error loading dynamically imported module') ||
    low.includes('chunkloaderror') ||
    low.includes('loading chunk')
  )
}

export class ErrorBoundary extends React.Component<{ children: React.ReactNode }, ErrorBoundaryState> {
  state: ErrorBoundaryState = { hasError: false, message: '', isChunkError: false }

  static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
    const msg = error instanceof Error ? `${error.name}: ${error.message}` : String(error || tr('未知渲染错误', 'Unknown rendering error'))
    return { hasError: true, message: msg, isChunkError: detectChunkLoadError(msg) }
  }

  componentDidCatch(error: unknown, info: React.ErrorInfo) {
    // 保留控制台堆栈，方便开发者定位
    console.error('[W-UI ErrorBoundary]', error, info?.componentStack)
  }

  render() {
    if (!this.state.hasError) return this.props.children
    const { isChunkError, message } = this.state
    return (
      <div
        style={{
          minHeight: '100vh',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          padding: 24,
          background: 'var(--bg-cream, #F9F5F0)',
          color: 'var(--text-primary, #4A3728)',
          fontFamily: 'system-ui, -apple-system, sans-serif',
        }}
      >
        <div
          style={{
            maxWidth: 460,
            width: '100%',
            background: '#fff',
            borderRadius: 18,
            padding: '24px 22px',
            boxShadow: '0 10px 30px rgba(74, 55, 40, 0.08)',
            border: '1px solid rgba(139, 98, 70, 0.14)',
          }}
        >
          <div style={{ fontSize: 16, fontWeight: 700, marginBottom: 8 }}>
            {isChunkError ? tr('检测到面板已更新到新版本', 'A new panel version is available') : tr('页面遇到了意外错误', 'Something went wrong')}
          </div>
          <div style={{ fontSize: 13, opacity: 0.8, lineHeight: 1.6, marginBottom: 14 }}>
            {isChunkError
              ? tr('当前标签页引用的旧版静态模块已在升级后失效，请点击下方按钮一次性刷新以加载最新界面（后台服务与节点不受影响）：', 'This tab is using files from an older version. Reload once to get the latest interface. Services and nodes are unaffected.')
              : tr('刚才的操作触发了前端异常（后台服务与节点不会受影响）。点击下方按钮即可恢复页面：', 'The interface ran into an error. Reload to restore the page. Services and nodes are unaffected.')}
          </div>
          {message && (
            <pre
              style={{
                fontSize: 11,
                lineHeight: 1.5,
                padding: '8px 10px',
                borderRadius: 10,
                background: 'rgba(139, 98, 70, 0.06)',
                overflowX: 'auto',
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-word',
                marginBottom: 16,
              }}
            >
              {message}
            </pre>
          )}
          <div style={{ display: 'flex', gap: 10 }}>
            <button
              type="button"
              onClick={() => window.location.reload()}
              style={{
                padding: '8px 16px',
                borderRadius: 10,
                border: 'none',
                background: '#6B4E3D',
                color: '#fff',
                fontSize: 13,
                fontWeight: 600,
                cursor: 'pointer',
              }}
            >
              {isChunkError ? tr('立即刷新加载新版本', 'Reload new version') : tr('刷新恢复页面', 'Reload page')}
            </button>
            {!isChunkError && (
              <button
                type="button"
                onClick={() => this.setState({ hasError: false, message: '', isChunkError: false })}
                style={{
                  padding: '8px 14px',
                  borderRadius: 10,
                  border: '1px solid rgba(107, 78, 61, 0.25)',
                  background: 'transparent',
                  color: 'inherit',
                  fontSize: 13,
                  cursor: 'pointer',
                }}
              >
                {tr('尝试继续', 'Try to continue')}
              </button>
            )}
          </div>
        </div>
      </div>
    )
  }
}
