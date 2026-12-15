import React from 'react'
import ReactDOM from 'react-dom/client'
import '@shared/meow.css'
import '@shared/skins.css'
import { ErrorBoundary } from '@shared/ErrorBoundary'
import { AdminApp } from '@admin/AdminApp'

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ErrorBoundary>
      <AdminApp />
    </ErrorBoundary>
  </React.StrictMode>
)
