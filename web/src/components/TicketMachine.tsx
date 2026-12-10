import { useMemo } from 'react'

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

  return (
    <div className={className}>
      {/* ── 外壳 ── */}
      <div
        className="rounded-[var(--r-lg)] border border-[var(--line)] bg-[var(--surface-2)] p-3"
        style={{ boxShadow: 'var(--shadow-2)' }}
      >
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

        {/* ── 出口 ──
            ⚠️ **比票宽** —— 票从缝里出来时两侧要露出缝的边缘，
              这才是"从机器里伸出来"的透视。
            ⚠️ **离壳体下沿有安全距离** —— 它是壳体上一个**独立的凹槽**，
              不是贴着边的装饰线。
            ⚠️ **立体** —— 上暗下亮：看着像一道切进壳体的缝。 */}
        <div className="mt-4 px-[14%]">
          <div
            className="h-[8px] w-full rounded-full"
            style={{
              background: 'var(--line)',
              boxShadow:
                'inset 0 2px 4px color-mix(in srgb, var(--ink) 42%, transparent), inset 0 -1px 0 color-mix(in srgb, white 50%, transparent)',
            }}
            title="小票出口"
          />
        </div>
      </div>

      {/* ── 票：从出口里探出来 ──
          ⚠️ **上沿盖住出口的下半**（负 margin），
            **上半露出**（票比出口窄，两侧也露出缝）。
            所以票的上沿不是被"贴住"，而是被"插进"缝里。 */}
      <div
        className="relative mx-auto -mt-[7px] w-[86%] rounded-b-[var(--r-sm)] border-x border-b border-[var(--line)] bg-[var(--surface)] px-3 pb-2.5 pt-4"
        style={{ boxShadow: 'var(--shadow-1)' }}
      >
        {/* 票面顶部：被出口压住的一条阴影 —— 出口的暗影落在票上，才有层次。 */}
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
