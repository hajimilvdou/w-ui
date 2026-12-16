import { tr } from './language.ts'
import React from 'react'

/** Single skin-adaptive shimmer bar using existing surface CSS variables. */
const Bar: React.FC<{ className?: string }> = ({ className = 'h-3.5 w-24' }) => (
  <div className={`rounded-lg m-subtle animate-pulse ${className}`} />
)

/** Table skeleton for list pages (Users, Nodes, Certificates, Audit Logs, Traffic Detail). */
export const TableSkeleton: React.FC<{ rows?: number; cols?: number; bare?: boolean }> = ({
  rows = 5,
  cols = 5,
  bare = false,
}) => {
  const content = (
    <div className="space-y-3" data-page-skeleton="table" aria-busy="true" aria-label={tr('正在加载数据', 'Loading data')}>
      <div className="flex items-center gap-4 pb-2.5 border-b m-border">
        {Array.from({ length: cols }).map((_, i) => (
          <Bar
            key={i}
            className={`h-3 ${i === 0 ? 'w-28' : i === cols - 1 ? 'w-16 ml-auto' : 'w-20'}`}
          />
        ))}
      </div>
      {Array.from({ length: rows }).map((_, r) => (
        <div key={r} className="flex items-center gap-4 py-2.5 border-b m-border last:border-b-0">
          {Array.from({ length: cols }).map((__, c) => (
            <Bar
              key={c}
              className={`h-4 ${
                c === 0
                  ? 'w-32'
                  : c === 1
                    ? 'w-24'
                    : c === cols - 1
                      ? 'w-20 ml-auto'
                      : 'w-28'
              }`}
            />
          ))}
        </div>
      ))}
    </div>
  )
  return bare ? content : <div className="m-card p-5">{content}</div>
}

/** Card grid skeleton for Servers, Plans, and Chains pages. */
export const CardGridSkeleton: React.FC<{ count?: number; cols?: 2 | 3 }> = ({
  count = 3,
  cols = 3,
}) => {
  const gridCls =
    cols === 2 ? 'grid-cols-1 lg:grid-cols-2' : 'grid-cols-1 md:grid-cols-2 lg:grid-cols-3'
  return (
    <div
      className={`grid ${gridCls} gap-4`}
      data-page-skeleton="cards"
      aria-busy="true"
      aria-label={tr('正在加载卡片', 'Loading cards')}
    >
      {Array.from({ length: count }).map((_, i) => (
        <div key={i} className="m-card p-5 space-y-4">
          <div className="flex items-center justify-between gap-3">
            <div className="space-y-2 flex-1">
              <Bar className="h-4 w-36" />
              <Bar className="h-3 w-24" />
            </div>
            <Bar className="h-6 w-14 rounded-full" />
          </div>
          <div className="rounded-xl m-subtle p-3.5 space-y-2.5">
            <div className="flex justify-between">
              <Bar className="h-3 w-16 opacity-60" />
              <Bar className="h-3 w-28 opacity-60" />
            </div>
            <div className="flex justify-between">
              <Bar className="h-3 w-16 opacity-60" />
              <Bar className="h-3 w-20 opacity-60" />
            </div>
          </div>
          <div className="flex items-center gap-2 pt-1">
            <Bar className="h-7 w-16 rounded-xl" />
            <Bar className="h-7 w-16 rounded-xl" />
            <Bar className="h-7 w-16 rounded-xl" />
          </div>
        </div>
      ))}
    </div>
  )
}

/** Dashboard skeleton for TrafficInfoPage & TrafficDetailPage. */
export const DashboardSkeleton: React.FC = () => (
  <div className="space-y-4" data-page-skeleton="dashboard" aria-busy="true" aria-label={tr('正在加载统计', 'Loading statistics')}>
    <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
      {Array.from({ length: 4 }).map((_, i) => (
        <div key={i} className="m-card p-4 space-y-2.5">
          <Bar className="h-3 w-24" />
          <Bar className="h-6 w-32" />
          <Bar className="h-3 w-20" />
        </div>
      ))}
    </div>
    <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
      <div className="lg:col-span-8 m-card p-5 space-y-4">
        <div className="flex items-center justify-between">
          <Bar className="h-4 w-40" />
          <Bar className="h-4 w-24" />
        </div>
        <Bar className="h-48 w-full rounded-2xl" />
      </div>
      <div className="lg:col-span-4 m-card p-5 space-y-3">
        <Bar className="h-4 w-28" />
        {Array.from({ length: 5 }).map((_, i) => (
          <div key={i} className="flex items-center justify-between gap-2">
            <Bar className="h-3.5 w-28" />
            <Bar className="h-3.5 w-16" />
          </div>
        ))}
      </div>
    </div>
  </div>
)

/** Split-pane skeleton for SettingsPage and TemplatesPage. */
export const SplitPaneSkeleton: React.FC = () => (
  <div
    className="grid grid-cols-1 lg:grid-cols-12 gap-5 items-start"
    data-page-skeleton="split"
    aria-busy="true"
    aria-label={tr('正在加载配置', 'Loading settings')}
  >
    <div className="lg:col-span-4 m-card p-5 space-y-3">
      <Bar className="h-4 w-32" />
      {Array.from({ length: 5 }).map((_, i) => (
        <Bar key={i} className="h-10 w-full rounded-xl" />
      ))}
    </div>
    <div className="lg:col-span-8 m-card p-6 space-y-4">
      <Bar className="h-5 w-44" />
      <Bar className="h-3 w-72" />
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-2">
        <Bar className="h-10 w-full rounded-xl" />
        <Bar className="h-10 w-full rounded-xl" />
        <Bar className="h-10 w-full rounded-xl" />
        <Bar className="h-10 w-full rounded-xl" />
      </div>
      <Bar className="h-24 w-full rounded-2xl" />
    </div>
  </div>
)
