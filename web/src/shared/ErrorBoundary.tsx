import React from 'react'

interface ErrorBoundaryState {
  hasError: boolean
  message: string
}

export class ErrorBoundary extends React.Component<{ children: React.ReactNode }, ErrorBoundaryState> {
  state: ErrorBoundaryState = { hasError: false, message: '' }

  static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
    const msg = error instanceof Error ? `${error.name}: ${error.message}` : String(error || '未知渲染错误')
    return { hasError: true, message: msg }
  }

  componentDidCatch(error: unknown, info: React.ErrorInfo) {
    // 保留控制台堆栈，方便开发者定位
    console.error('[W-UI ErrorBoundary]', error, info?.componentStack)
  }

  render() {
    if (!this.state.hasError) return this.props.children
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
          <div style={{ fontSize: 16, fontWeight: 700, marginBottom: 8 }}>页面遇到了意外错误</div>
          <div style={{ fontSize: 13, opacity: 0.8, lineHeight: 1.6, marginBottom: 14 }}>
            刚才的操作触发了前端异常（后台服务与节点不会受影响）。点击下方按钮即可恢复页面：
          </div>
          {this.state.message && (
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
              {this.state.message}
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
              刷新恢复页面
            </button>
            <button
              type="button"
              onClick={() => this.setState({ hasError: false, message: '' })}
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
              尝试继续
            </button>
          </div>
        </div>
      </div>
    )
  }
}
