import React from 'react'
import ReactDOM from 'react-dom/client'
import '@shared/meow.css'
import '@shared/skins.css'
import { AdminApp } from '@admin/AdminApp'

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <AdminApp />
  </React.StrictMode>
)
