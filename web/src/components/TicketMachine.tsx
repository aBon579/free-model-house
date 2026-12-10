import { useLayoutEffect, useMemo, useRef, useState } from 'react'

/**
 * **小票机**（装饰件）—— 运行时信息小票的"打印机"。
 *
 * ⚠️ **纯装饰** —— 按钮不拨动、灯不真的亮、显示屏不真的刷新。
 *   它存在的意义是：让那块信息看起来像**打印出来的一条**，
 *   而不是随手拼的几个数字。
 *
 * ⚠️ **条形码是画出来的** —— 不承载可解码的信息。
 */

/** 一条装饰用条形码（宽窄由散列决定 —— 同一文本每次渲染一致）。 */
function fakeBars(seed: string, count = 40): boolean[] {
  let h = 2166136261
  for (const c of seed) {
    h ^= c.charCodeAt(0)
    h = Math.imul(h, 16777619)
  }
  const out: boolean[] = []
  for (let i = 0; i < count; i++) {
    h ^= h << 13
    h ^= h >>> 17
    h ^= h << 5
    out.push((h & 0xff) > 110)
  }
  return out
}

/** 星期（英文缩写）。 */
function weekday(ms: number): string {
  const names = ['SUN', 'MON', 'TUE', 'WED', 'THU', 'FRI', 'SAT']
  return names[new Date(ms).getDay()]
}

/** MM/DD。 */
function monthDay(ms: number): string {
  const d = new Date(ms)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getMonth() + 1)}/${p(d.getDate())}`
}

/** YYYYMMDD —— 小票上的单号。 */
function ticketNo(ms: number): string {
  const d = new Date(ms)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}`
}

/**
 * 小票机。
 *
 * @param now 显示屏上的日期（默认当前时刻）。
 */
export function TicketMachine({
  now = Date.now(),
  rows,
  className,
}: {
  /** 显示屏上的日期（默认当前时刻）。 */
  now?: number
  /** 印在票纸上的数据行。 */
  rows: Array<[string, React.ReactNode]>
  /** 外层类名。 */
  className?: string
}) {
  const bars = useMemo(() => fakeBars('fmh-ticket'), [])
  const no = ticketNo(now)

  const shellRef = useRef<HTMLDivElement>(null)
  const outletRef = useRef<HTMLDivElement>(null)
  // ticketMargin 是小票要**往上挪**多少（负值）。
  //
  // ⚠️ **票的上沿落在出口上沿往下 5px 处** ——
  //
  //	出口高 11px，票从 m+5 开始 → 出口的上 5px 完全可见，
  //	下 6px 被票盖住（"遮住大部分"），左右也各露出一条缝的边缘。
  //
  // ⚠️ **必须实测** —— 壳体高度取决于内容（显示屏、toggle…），
  //   写死数值会在内容一变就错位。
  const [ticketMargin, setTicketMargin] = useState<number | undefined>(undefined)

  useLayoutEffect(() => {
    const shell = shellRef.current
    const outlet = outletRef.current
    if (!shell || !outlet) return
    const x = shell.getBoundingClientRect().bottom
    const m = outlet.getBoundingClientRect().top
    // 票的上沿 = m + 5（出口上沿往下 5px）。
    setTicketMargin(m + 5 - x)
  }, [])

  return (
    <div className={className}>
      {/* ── 外壳 ──
          ⚠️ **横向不留 padding** —— 内边距给里面的内容块，
            这样"出口"与"小票"的宽度都以同一个盒子为基准，
            才能保证出口比票宽。 */}
      <div
        ref={shellRef}
        className="relative z-0 rounded-[var(--r-lg)] border border-[var(--line)] bg-[var(--surface-2)]"
        style={{ boxShadow: 'var(--shadow-2)' }}
      >
        <div className="p-3">
          {/* 顶栏：品牌字 + 指示灯 */}
          <div className="flex items-start justify-between">
            <div>
              <div className="text-[15px] font-bold leading-none tracking-[0.14em] text-[var(--ink)]">
                FREE MODEL HOUSE
              </div>
              <div className="mt-1 h-[2px] w-14 rounded-full bg-[var(--accent)]" />
            </div>
            <span
              className="mt-0.5 h-2 w-2 shrink-0 rounded-full"
              style={{
                background: 'var(--switch-on)',
                boxShadow:
                  '0 0 0 1px color-mix(in srgb, var(--switch-on) 45%, transparent), 0 0 7px 1px color-mix(in srgb, var(--switch-on) 65%, transparent)',
              }}
              title="就绪"
            />
          </div>

          {/* 显示屏 */}
          <div className="mt-3 rounded-[var(--r-sm)] border border-[var(--line)] bg-[var(--ink)] px-2.5 py-2">
            <div className="flex items-baseline justify-between font-[family-name:var(--mono)] text-[11px] leading-[15px] text-[var(--surface)]">
              <span>{monthDay(now)}</span>
              <span>{weekday(now)}</span>
            </div>
            <div className="mt-0.5 font-[family-name:var(--mono)] text-[12px] leading-[16px] text-[var(--surface)]">
              Free model house tickets
            </div>
          </div>

          {/* 底栏：toggle 在右下角 */}
          <div className="mt-3 flex items-end justify-end">
            {/* toggle 槽 —— 凹陷的暗边 + 立体的胶囊旋钮。 */}
            <div
              className="relative h-[18px] w-[42px] shrink-0 rounded-full"
              style={{
                background: 'var(--surface)',
                boxShadow:
                  'inset 0 1px 3px color-mix(in srgb, var(--ink) 28%, transparent), inset 0 -1px 0 color-mix(in srgb, var(--surface) 92%, black)',
              }}
              title="装饰"
            >
              <span
                className="absolute top-[2px] h-[14px] w-[18px] rounded-full"
                style={{
                  left: 21,
                  background:
                    'linear-gradient(180deg, var(--surface) 0%, var(--surface-2) 100%)',
                  boxShadow:
                    '0 1px 2px color-mix(in srgb, var(--ink) 35%, transparent), inset 0 1px 0 color-mix(in srgb, white 55%, transparent)',
                }}
              />
              <span
                className="absolute top-[3px] text-[7px] font-bold leading-[12px] text-[var(--ink-3)]"
                style={{ left: 4 }}
              >
                I
              </span>
              <span
                className="absolute top-[3px] text-[7px] font-bold leading-[12px] text-[var(--ink-3)]"
                style={{ right: 4 }}
              >
                O
              </span>
            </div>
          </div>

          {/* ── 出口：壳体最下面的一个元件 ──
              ⚠️ **比票宽** —— 票从它里面出来时左右两边露出缝的边缘。
              ⚠️ **立体** —— 上暗下亮：看着像一道切进去的缝。 */}
          <div className="mt-4 mx-[7%]">
            <div
              ref={outletRef}
              className="h-[11px] w-full rounded-full"
              style={{
                background: 'var(--line)',
                boxShadow:
                  'inset 0 2px 4px color-mix(in srgb, var(--ink) 42%, transparent), inset 0 -1px 0 color-mix(in srgb, white 50%, transparent)',
              }}
              title="小票出口"
            />
          </div>
        </div>
      </div>

      {/* ── 票 ──
          上沿 = (m - x) / 2 + x（m 出口上沿、x 外壳下沿），
          也就是 m 与 x 的中点 —— 用负 margin 把它从外壳下沿往上挪。

          ⚠️ 票比出口**窄** —— 左右两边露出缝的边缘。 */}
      <div
        className="relative z-10 mx-auto w-[76%] rounded-b-[var(--r-sm)] border-x border-b border-[var(--line)] bg-[var(--surface)] px-3 pb-2.5 pt-3"
        style={{
          marginTop: ticketMargin,
          boxShadow: 'var(--shadow-1)',
        }}
      >
        {/* 票面顶部：压在出口上的暗影。 */}
        <div
          className="pointer-events-none absolute inset-x-0 top-0 h-[7px]"
          style={{
            background:
              'linear-gradient(180deg, color-mix(in srgb, var(--ink) 26%, transparent) 0%, transparent 100%)',
          }}
        />

        {/* 票纸内容 */}
        <div className="space-y-[3px]">
          {rows.map(([label, value]) => (
            <div key={label} className="flex items-baseline justify-between gap-3">
              <span className="text-[11px] text-[var(--ink-3)]">{label}</span>
              <span className="tnum truncate text-[11.5px] font-medium text-[var(--ink)]">
                {value}
              </span>
            </div>
          ))}
        </div>

        {/* 条形码 + 编码 */}
        <div className="mt-2.5 border-t border-dashed border-[var(--line)] pt-2">
          <div className="flex h-[30px] items-stretch justify-center gap-[1.5px] overflow-hidden">
            {bars.map((wide, i) => (
              <span
                key={i}
                style={{
                  width: wide ? '3px' : '1px',
                  background: 'var(--ink)',
                  opacity: 0.86,
                }}
              />
            ))}
          </div>
          <div className="mono mt-1 text-center text-[9.5px] tracking-wide text-[var(--ink-3)]">
            NO. {no}
          </div>
        </div>
      </div>
    </div>
  )
}
