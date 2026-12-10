import { useMemo } from 'react'

/**
 * **小票机**（装饰件）—— 运行时信息小票的"打印机"。
 *
 * ⚠️ **纯装饰** —— 按钮不拨动、灯不真的亮、显示屏不真的刷新。
 *   它存在的意义是：让那块信息看起来像**打印出来的一条**，
 *   而不是随手拼的几个数字。
 *
 * ⚠️ **条形码是画出来的** —— 不承载可解码的信息。
 *   真要扫码查状态，应该扫**地址**而不是版本号；
 *   这里画一条"看着像那么回事"的条形码，是为了让小票完整。
 */

/** 一条装饰用条形码（宽窄随机但确定 —— 每次渲染都一样）。 */
function fakeBars(seed: string, count = 44): boolean[] {
  // 用字符码做种子的简单散列，保证同一文本每次渲染结果一致。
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

/** 星期（中文）。 */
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
export function TicketMachine({ now = Date.now() }: { now?: number }) {
  const bars = useMemo(() => fakeBars('fmh-ticket'), [])
  const no = ticketNo(now)

  return (
    <div className="fmh-printer select-none">
      {/* 外壳 */}
      <div className="rounded-[var(--r-lg)] border border-[var(--line)] bg-[var(--surface-2)] p-3 shadow-[var(--shadow-2)]">
        {/* 顶栏：品牌字 + 指示灯 */}
        <div className="flex items-start justify-between">
          <div>
            <div className="text-[15px] font-bold leading-none tracking-[0.14em] text-[var(--ink)]">
              FREE MODEL HOUSE
            </div>
            <div className="mt-1 h-[2px] w-14 rounded-full bg-[var(--accent)]" />
          </div>
          {/* 绿色指示灯 */}
          <span
            className="mt-0.5 h-2 w-2 rounded-full"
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

        {/* 底栏：toggle + 出口 */}
        <div className="mt-3 flex items-end justify-between">
          {/* toggle 槽 —— 做出纵深：外槽是凹陷的暗边，
              拨钮是一颗立体的胶囊。 */}
          <div
            className="relative h-[18px] w-[42px] rounded-full"
            style={{
              background: 'var(--surface)',
              boxShadow:
                'inset 0 1px 3px color-mix(in srgb, var(--ink) 28%, transparent), inset 0 -1px 0 color-mix(in srgb, var(--surface) 90%, black)',
            }}
            title="装饰"
          >
            {/* 拨钮（右 = 开） */}
            <span
              className="absolute top-[2px] h-[14px] w-[18px] rounded-full"
              style={{
                left: 21,
                background: 'linear-gradient(180deg, var(--surface) 0%, var(--surface-2) 100%)',
                boxShadow:
                  '0 1px 2px color-mix(in srgb, var(--ink) 35%, transparent), inset 0 1px 0 color-mix(in srgb, white 55%, transparent)',
              }}
            />
            {/* 槽里的 ON 标 */}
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

          {/* 出口 —— 一条带圆角的粗线 */}
          <div
            className="h-[5px] w-[92px] rounded-full"
            style={{
              background: 'var(--line)',
              boxShadow: 'inset 0 1px 2px color-mix(in srgb, var(--ink) 30%, transparent)',
            }}
            title="小票出口"
          />
        </div>
      </div>

      {/* ── 出口里探出来的小票（没撕开）── */}
      <div
        className="relative mx-auto -mt-1 w-[94%] rounded-b-[var(--r-md)] border-x border-b border-[var(--line)] bg-[var(--surface)] px-3 pb-2.5 pt-2.5"
        style={{ boxShadow: 'var(--shadow-1)' }}
      >
        {/* 条形码（装饰） */}
        <div className="flex h-[34px] items-stretch justify-center gap-[1.5px] overflow-hidden">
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
        {/* 编码 */}
        <div className="mono mt-1 text-center text-[9.5px] tracking-wide text-[var(--ink-3)]">
          NO. {no}
        </div>
      </div>
    </div>
  )
}
