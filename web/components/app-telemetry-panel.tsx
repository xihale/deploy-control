'use client'

import { useState } from 'react'
import {
  ActivityIcon,
  BugIcon,
  CheckIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  CopyIcon,
  Link2Icon,
  SearchIcon,
  SparklesIcon,
  Trash2Icon,
  XIcon,
} from 'lucide-react'
import { useAuth } from '@/components/auth-provider'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useAppErrors, useAppTelemetry } from '@/hooks/use-api'
import { ApiError, deleteJson, getJson, postJson } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import type {
  AppBreakdownItem,
  AppErrorRecord,
  AppErrorShareResponse,
} from '@/lib/types'
import { cn } from '@/lib/utils'

const PAGE_SIZE = 15

function BreakdownCard({
  title,
  items,
}: {
  title: string
  items: AppBreakdownItem[]
}) {
  return (
    <div className="rounded-xl border bg-background/60 p-3.5 space-y-2.5">
      <div className="text-xs font-medium text-muted-foreground">{title}</div>
      {items.length === 0 ? (
        <div className="text-xs text-muted-foreground py-2">暂无数据</div>
      ) : (
        <div className="space-y-2">
          {items.slice(0, 8).map((item) => {
            const pct = Math.round(item.share * 1000) / 10
            return (
              <div key={item.key} className="space-y-1">
                <div className="flex items-center justify-between gap-2 text-xs">
                  <span className="truncate font-mono" title={item.key}>
                    {item.key}
                  </span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatNumber(item.count)} ({pct}%)
                  </span>
                </div>
                <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                  <div
                    className="h-full rounded-full bg-primary/80"
                    style={{ width: `${Math.max(2, Math.min(100, pct))}%` }}
                  />
                </div>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}

function MiniDauChart({
  daily,
}: {
  daily: { date: string; dau: number }[]
}) {
  if (daily.length === 0) {
    return (
      <div className="rounded-xl border bg-background/60 p-4 text-xs text-muted-foreground">
        所选时间范围内暂无客户端匿名心跳记录
      </div>
    )
  }
  const maxVal = Math.max(1, ...daily.map((d) => d.dau))
  return (
    <div className="rounded-xl border bg-background/60 p-4 space-y-2">
      <div className="flex items-center justify-between text-xs text-muted-foreground">
        <span>客户端每日活跃趋势（无设备 ID 聚合计数）</span>
        <span className="font-mono">
          {daily[0]?.date} ~ {daily[daily.length - 1]?.date}
        </span>
      </div>
      <div className="flex h-28 items-end gap-1 pt-2">
        {daily.map((pt) => {
          const hPct = pt.dau > 0 ? Math.max(8, Math.round((pt.dau / maxVal) * 100)) : 2
          return (
            <div
              key={pt.date}
              title={`${pt.date}: ${pt.dau} DAU`}
              className="group relative flex h-full flex-1 flex-col justify-end"
            >
              <div
                className={cn(
                  'w-full rounded-t-sm transition-colors',
                  pt.dau > 0
                    ? 'bg-primary/75 group-hover:bg-primary'
                    : 'bg-muted/70',
                )}
                style={{ height: `${hPct}%` }}
              />
            </div>
          )
        })}
      </div>
      <div className="flex items-center justify-between text-[11px] font-mono text-muted-foreground">
        <span>{daily[0]?.date}</span>
        <span>峰值 {formatNumber(maxVal)}</span>
        <span>{daily[daily.length - 1]?.date}</span>
      </div>
    </div>
  )
}

export function AppTelemetryPanel({
  site,
  range,
  from,
  to,
}: {
  site: string
  range: string
  from: string
  to: string
}) {
  const { token } = useAuth()
  const rangeParams = from && to ? { from, to } : { range }
  const telemetry = useAppTelemetry(site, rangeParams)

  const [q, setQ] = useState('')
  const [page, setPage] = useState(0)
  const [codeLookup, setCodeLookup] = useState('')
  const [selectedError, setSelectedError] = useState<AppErrorRecord | null>(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const [detailErr, setDetailErr] = useState('')

  const [ttlHours, setTtlHours] = useState(24)
  const [shareLoading, setShareLoading] = useState(false)
  const [shareInfo, setShareInfo] = useState<AppErrorShareResponse | null>(null)
  const [copiedKey, setCopiedKey] = useState<string | null>(null)

  const errors = useAppErrors(site, {
    q: q.trim() || undefined,
    limit: PAGE_SIZE,
    offset: page * PAGE_SIZE,
  })

  if (!site || site === '_all') return null
  if (!telemetry.data?.enabled && !errors.data?.enabled) return null

  async function openErrorDetail(code: string) {
    const clean = code.trim().toUpperCase()
    if (!clean) return
    setDetailLoading(true)
    setDetailErr('')
    setShareInfo(null)
    try {
      const rec = await getJson<AppErrorRecord>(
        `/api/analytics/app-errors/${encodeURIComponent(clean)}?site=${encodeURIComponent(site)}`,
        token,
      )
      setSelectedError(rec)
    } catch (err) {
      setDetailErr(err instanceof ApiError ? err.message : '加载报错详情失败')
    } finally {
      setDetailLoading(false)
    }
  }

  async function handleCreateShare() {
    if (!selectedError) return
    setShareLoading(true)
    setDetailErr('')
    try {
      const res = await postJson<AppErrorShareResponse>(
        `/api/analytics/app-errors/${encodeURIComponent(selectedError.code)}/share`,
        token,
        { site, ttl_hours: ttlHours },
      )
      setShareInfo(res)
    } catch (err) {
      setDetailErr(err instanceof ApiError ? err.message : '生成临时链接失败')
    } finally {
      setShareLoading(false)
    }
  }

  async function handleRevokeShare() {
    if (!shareInfo) return
    try {
      await deleteJson(
        `/api/analytics/app-errors/shares/${encodeURIComponent(shareInfo.token)}`,
        token,
      )
      setShareInfo(null)
    } catch (err) {
      setDetailErr(err instanceof ApiError ? err.message : '撤销失败')
    }
  }

  function fullShareUrl(path: string): string {
    if (typeof window === 'undefined') return path
    return `${window.location.origin}${path}`
  }

  async function copyText(key: string, text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedKey(key)
      setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 2000)
    } catch {
      // ignore clipboard errors
    }
  }

  const t = telemetry.data
  const errTotal = errors.data?.total ?? 0
  const errPages = Math.max(1, Math.ceil(errTotal / PAGE_SIZE))

  return (
    <div className="space-y-4">
      {/* 1. 客户端匿名日活 */}
      {t?.enabled && (
        <section className="rounded-2xl border bg-card p-5 space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <ActivityIcon className="size-4 text-primary" />
              <h2 className="text-base font-semibold">客户端匿名日活（App DAU）</h2>
            </div>
            <span className="text-xs text-muted-foreground">
              来源：自建无设备 ID 每日心跳
            </span>
          </div>

          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="rounded-xl border bg-background/60 p-3.5">
              <div className="text-xs text-muted-foreground">最新日活</div>
              <div className="mt-1 text-2xl font-semibold tabular-nums">
                {formatNumber(t.latest_dau)}
              </div>
            </div>
            <div className="rounded-xl border bg-background/60 p-3.5">
              <div className="text-xs text-muted-foreground">周期累计活跃人次</div>
              <div className="mt-1 text-2xl font-semibold tabular-nums">
                {formatNumber(t.total_dau)}
              </div>
            </div>
            <div className="rounded-xl border bg-background/60 p-3.5">
              <div className="text-xs text-muted-foreground">活跃日均 DAU</div>
              <div className="mt-1 text-2xl font-semibold tabular-nums">
                {t.avg_dau.toFixed(1)}
              </div>
            </div>
            <div className="rounded-xl border bg-background/60 p-3.5">
              <div className="text-xs text-muted-foreground">峰值 DAU</div>
              <div className="mt-1 flex items-baseline gap-2">
                <span className="text-2xl font-semibold tabular-nums">
                  {formatNumber(t.peak_dau)}
                </span>
                {t.peak_date && (
                  <span className="font-mono text-xs text-muted-foreground">
                    {t.peak_date}
                  </span>
                )}
              </div>
            </div>
          </div>

          <MiniDauChart daily={t.daily} />

          <div className="grid gap-3 md:grid-cols-3">
            <BreakdownCard title="应用版本分布" items={t.versions} />
            <BreakdownCard title="渠道分布" items={t.channels} />
            <BreakdownCard title="系统版本分布" items={t.oses} />
          </div>
        </section>
      )}

      {/* 2. 客户端报错排查 + AI 临时分享链接 */}
      {errors.data?.enabled && (
        <section className="rounded-2xl border bg-card p-5 space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2">
              <BugIcon className="size-4 text-primary" />
              <h2 className="text-base font-semibold">客户端错误排查与 AI 临时分享</h2>
              <span className="rounded-full bg-muted px-2 py-0.5 font-mono text-xs text-muted-foreground">
                {errTotal} 条
              </span>
            </div>

            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault()
                openErrorDetail(codeLookup)
              }}
            >
              <Input
                value={codeLookup}
                onChange={(e) => setCodeLookup(e.target.value)}
                placeholder="输入识别码如 GK-XXXX-XXXX"
                className="h-8 w-52 font-mono text-xs"
              />
              <Button type="submit" size="sm" variant="outline" disabled={detailLoading}>
                直达排查
              </Button>
            </form>
          </div>

          {detailErr && (
            <div className="rounded-lg border border-destructive/40 bg-destructive/10 px-3 py-2 text-xs text-destructive">
              {detailErr}
            </div>
          )}

          {/* 展开的错误详情与 AI 分享卡片 */}
          {selectedError && (
            <div className="rounded-xl border border-primary/30 bg-background p-4 space-y-3">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="rounded bg-primary/15 px-2 py-0.5 font-mono text-xs font-semibold text-primary">
                      {selectedError.code}
                    </span>
                    {selectedError.fatal && (
                      <span className="rounded bg-destructive/15 px-1.5 py-0.5 text-[11px] font-medium text-destructive">
                        FATAL
                      </span>
                    )}
                    <span className="text-xs text-muted-foreground font-mono">
                      {selectedError.platform}/{selectedError.channel} · v{selectedError.version} · {selectedError.os}
                      {selectedError.device_model ? ` · ${selectedError.device_model}` : ''}
                    </span>
                  </div>
                  <div className="text-sm font-medium">{selectedError.summary}</div>
                  <div className="text-xs text-muted-foreground">
                    来源：{selectedError.source} · 上报时间：{selectedError.received_at}
                    {selectedError.note ? ` · 用户备注：${selectedError.note}` : ''}
                  </div>
                </div>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    setSelectedError(null)
                    setShareInfo(null)
                  }}
                >
                  <XIcon className="size-4" />
                </Button>
              </div>

              {/* 快捷操作栏：复制堆栈 + 生成给 AI 的临时链接 */}
              <div className="flex flex-wrap items-center gap-2 border-y py-2.5">
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => copyText('stack', selectedError.detail || selectedError.summary)}
                >
                  {copiedKey === 'stack' ? (
                    <CheckIcon className="mr-1.5 size-3.5" />
                  ) : (
                    <CopyIcon className="mr-1.5 size-3.5" />
                  )}
                  {copiedKey === 'stack' ? '已复制堆栈' : '复制堆栈'}
                </Button>

                <div className="flex items-center gap-1.5">
                  <select
                    aria-label="临时链接有效期"
                    value={ttlHours}
                    onChange={(e) => setTtlHours(Number(e.target.value))}
                    className="h-8 rounded-md border bg-card px-2 text-xs"
                  >
                    <option value={1}>1 小时有效</option>
                    <option value={24}>24 小时有效</option>
                    <option value={72}>3 天有效</option>
                    <option value={168}>7 天有效</option>
                  </select>
                  <Button
                    type="button"
                    size="sm"
                    disabled={shareLoading}
                    onClick={handleCreateShare}
                  >
                    <SparklesIcon className="mr-1.5 size-3.5" />
                    {shareLoading ? '生成中…' : '生成 AI 临时链接'}
                  </Button>
                </div>
              </div>

              {shareInfo && (
                <div className="rounded-lg border bg-muted/40 p-3 space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="flex items-center gap-1.5 font-medium">
                      <Link2Icon className="size-3.5 text-primary" />
                      免登录临时 Markdown 链接（过期时间：{shareInfo.expires_at}）
                    </span>
                    <button
                      type="button"
                      onClick={handleRevokeShare}
                      className="inline-flex items-center gap-1 text-destructive hover:underline"
                    >
                      <Trash2Icon className="size-3" />
                      立即撤销
                    </button>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <code className="min-w-0 flex-1 truncate rounded bg-background px-2 py-1 font-mono text-xs border">
                      {fullShareUrl(shareInfo.path)}
                    </code>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => copyText('url', fullShareUrl(shareInfo.path))}
                    >
                      {copiedKey === 'url' ? '已复制链接' : '复制链接'}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() =>
                        copyText(
                          'prompt',
                          `请帮我排查这个工课（${site}）客户端报错（识别码 ${selectedError.code}），完整脱敏堆栈与环境见：${fullShareUrl(shareInfo.path)}`,
                        )
                      }
                    >
                      {copiedKey === 'prompt' ? '已复制提示词' : '复制 AI 提示词'}
                    </Button>
                  </div>
                </div>
              )}

              <pre className="max-h-72 overflow-auto rounded-lg bg-muted/60 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all">
                {selectedError.detail || '(无堆栈详情)'}
              </pre>
            </div>
          )}

          {/* 搜索过滤 + 最近列表 */}
          <div className="relative max-w-sm">
            <SearchIcon className="pointer-events-none absolute left-2.5 top-2 size-4 text-muted-foreground" />
            <Input
              value={q}
              onChange={(e) => {
                setQ(e.target.value)
                setPage(0)
              }}
              placeholder="筛选识别码、版本、机型或报错摘要…"
              className="h-8 pl-8 text-xs"
            />
          </div>

          {errors.data.rows.length === 0 ? (
            <div className="rounded-xl border border-dashed p-6 text-center text-xs text-muted-foreground">
              暂无匹配的客户端报错记录
            </div>
          ) : (
            <div className="overflow-x-auto rounded-xl border">
              <table className="w-full text-left text-xs">
                <thead className="border-b bg-muted/40 text-muted-foreground">
                  <tr>
                    <th className="px-3 py-2 font-medium">识别码</th>
                    <th className="px-3 py-2 font-medium">版本 / 系统</th>
                    <th className="px-3 py-2 font-medium">来源与摘要</th>
                    <th className="px-3 py-2 font-medium">时间</th>
                  </tr>
                </thead>
                <tbody className="divide-y">
                  {errors.data.rows.map((row) => (
                    <tr
                      key={row.code}
                      onClick={() => openErrorDetail(row.code)}
                      className={cn(
                        'cursor-pointer transition-colors hover:bg-muted/40',
                        selectedError?.code === row.code && 'bg-primary/5',
                      )}
                    >
                      <td className="px-3 py-2 font-mono whitespace-nowrap">
                        <span className="font-medium text-primary">{row.code}</span>
                        {row.fatal && (
                          <span className="ml-1.5 rounded bg-destructive/15 px-1 py-0.5 text-[10px] text-destructive">
                            FATAL
                          </span>
                        )}
                      </td>
                      <td className="px-3 py-2 font-mono whitespace-nowrap text-muted-foreground">
                        v{row.version} · {row.channel} · {row.os}
                      </td>
                      <td className="px-3 py-2 max-w-md truncate">
                        <span className="text-muted-foreground">[{row.source}]</span>{' '}
                        {row.summary}
                      </td>
                      <td className="px-3 py-2 font-mono whitespace-nowrap text-muted-foreground">
                        {row.received_at.replace('T', ' ').replace('Z', '')}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          {errPages > 1 && (
            <div className="flex items-center justify-end gap-2 text-xs text-muted-foreground">
              <span>
                第 {page + 1} / {errPages} 页
              </span>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={page === 0}
                onClick={() => setPage((p) => Math.max(0, p - 1))}
              >
                <ChevronLeftIcon className="size-3.5" />
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={page + 1 >= errPages}
                onClick={() => setPage((p) => p + 1)}
              >
                <ChevronRightIcon className="size-3.5" />
              </Button>
            </div>
          )}
        </section>
      )}
    </div>
  )
}
