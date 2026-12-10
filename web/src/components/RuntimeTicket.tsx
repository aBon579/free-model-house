import { Barcode } from './Barcode'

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
 * **运行信息小票** —— 首页右下角的一块信息板。
 *
 * ⚠️ **没有标题** —— 它不是一"张卡片"，是贴在状态板上的一张小票：
 *   上半是几行数据，下半是能扫的条形码。
 *
 * ⚠️ **条形码装的是什么** —— 网关自己的地址 + 版本 + 启动时刻。
 *   扫出来的是"这台机器是谁、在哪、什么时候起的"，
 *   贴到设备标签上就能对上号。
 */
export function RuntimeTicket({
  startedAt,
  egressIp,
  egressCountry,
  totalRequests,
  lastProbeAt,
  barcodeValue,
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
  /** 条形码内容。 */
  barcodeValue: string
  /** 外层类名（用来控制对齐）。 */
  className?: string
}) {
  const uptime =
    startedAt && startedAt > 0 ? Date.now() - startedAt : 0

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
    <div
      className={
        'fmh-ticket rounded-[var(--r-md)] border border-[var(--line)] bg-[var(--surface)] px-3.5 py-3 ' +
        (className ?? '')
      }
    >
      {rows.map(([label, value]) => (
        <div
          key={label}
          className="flex items-baseline justify-between gap-3 py-[3px]"
        >
          <span className="text-[11.5px] text-[var(--ink-3)]">{label}</span>
          <span className="tnum truncate text-[12.5px] font-medium text-[var(--ink)]">
            {value}
          </span>
        </div>
      ))}

      {/* 条形码 —— 机器读的，人眼读上面那几行。 */}
      <div className="mt-2.5 border-t border-dashed border-[var(--line)] pt-2.5">
        <Barcode value={barcodeValue} />
        <div className="mono mt-1 truncate text-center text-[10px] text-[var(--ink-3)]">
          {barcodeValue}
        </div>
      </div>
    </div>
  )
}
