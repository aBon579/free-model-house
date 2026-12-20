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
 * ⚠️ 数据**印在票纸上**（跟着票从机器里出来），不是浮在旁边的卡片。
 */
export function RuntimeTicket({
  startedAt,
  egressIp,
  egressCountry,
  totalRequests,
  lastProbeAt,
  notice,
  float,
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
  /** 公告内容 —— toggle 打开后印在加长的小票上。 */
  notice?: string
  /** 票纸压在别的卡片上吗 —— 压着时阴影加深一档。 */
  float?: boolean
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

  return <TicketMachine rows={rows} notice={notice} float={float} className={className} />
}
