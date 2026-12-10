import { TicketMachine } from './TicketMachine'

/**
 * **运行时长** —— 从进程启动到现在。
 *
 * ⚠️ 超过一天要显示"天" —— 只显示"23:59:59"会让人以为服务刚重启。
 */
export function formatUptime(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—'
  const s = Math.floor(ms / 1000)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (d > 0) return `${d} 天 ${h} 小时`
  if (h > 0) return `${h} 小时 ${m} 分`
  return `${m} 分 ${s % 60} 秒`
}

/** 时刻（精确到秒）。 */
export function formatClock(ms: number): string {
  if (!ms) return '—'
  const d = new Date(ms)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/**
 * **运行信息小票** —— 首页右下角那块信息板。
 *
 * ⚠️ **没有标题** —— 它不是一"张卡片"，是贴在状态板上的一张小票：
 *   上半是几行数据，下半是能扫的条形码。
 */
export function RuntimeTicket({
  startedAt,
  egressIp,
  egressCountry,
  totalRequests,
  lastProbeAt,
  className,
}: {
  /** 进程启动时刻（epoch ms）。 */
  startedAt?: number
  /** 出口 IP。 */
  egressIp?: string
  /** 出口国家/地区码。 */
  egressCountry?: string
  /** 累计请求数。 */
  totalRequests?: number
  /** 上次探测时刻（epoch ms）。 */
  lastProbeAt?: number
  /** 外层类名（用来控制对齐）。 */
  className?: string
}) {
  const uptime = startedAt && startedAt > 0 ? Date.now() - startedAt : 0

  const rows: Array<[string, React.ReactNode]> = [
    ['运行时长', formatUptime(uptime)],
    [
      '出口',
      egressIp
        ? `${egressIp}${egressCountry ? ` (${egressCountry})` : ''}`
        : '未知',
    ],
    ['累计请求', `${(totalRequests ?? 0).toLocaleString()} 次`],
    ['上次探测', formatClock(lastProbeAt ?? 0)],
  ]

  return (
    <div className={className}>
      {/* 小票机 —— 外壳 + 从出口探出来的票身 */}
      <TicketMachine />

      {/* 票面上的数据 —— 印在票纸上 */}
      <div className="mt-2 rounded-[var(--r-sm)] border border-[var(--line)] bg-[var(--surface)] px-3 py-2">
        {rows.map(([label, value]) => (
          <div
            key={label}
            className="flex items-baseline justify-between gap-3 py-[2px]"
          >
            <span className="text-[11.5px] text-[var(--ink-3)]">{label}</span>
            <span className="tnum truncate text-[12px] font-medium text-[var(--ink)]">
              {value}
            </span>
          </div>
        ))}
      </div>
    </div>
  )
}
