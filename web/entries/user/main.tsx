import React from 'react'
import { createRoot } from 'react-dom/client'
import '@shared/meow.css'
import '@shared/skins.css'
import { UserApp } from '@user/UserApp'

createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <UserApp />
  </React.StrictMode>
)
