import type { Access } from './permissions'
import { createContext, useContext } from 'react'

/** 仅负责展示。所有受限操作由后端校验当前管理员会话。 */
export const OwnerContext = createContext(false)
export const useOwner = () => useContext(OwnerContext)

export const AccessContext = createContext<Access>({})
export const useAccess = () => useContext(AccessContext)
