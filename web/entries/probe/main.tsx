import React from 'react'
import { createRoot } from 'react-dom/client'
import '@probe/probe.css'
import '@shared/skins.css'
import { ProbeApp } from '@probe/ProbeApp'

createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ProbeApp />
  </React.StrictMode>
)
