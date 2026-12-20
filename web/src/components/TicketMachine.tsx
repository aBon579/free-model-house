import { useLayoutEffect, useMemo, useRef, useState } from 'react'

/**
 * **小票机** —— 运行时信息小票的"打印机"。
 *
 * ⚠️ 右下角的 toggle **是真开关** —— 打开后小票会向下吐出加长的一段，
 *   分割线上方印公告内容（空公告显示占位文案），加长的部分**盖住**下方
 *   的卡片（用测量的负 margin 补偿，卡片不挪窝）；关闭则收回默认长度。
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
  notice,
  float,
  className,
}: {
  /** 显示屏上的日期（默认当前时刻）。 */
  now?: number
  /** 印在票纸上的数据行。 */
  rows: Array<[string, React.ReactNode]>
  /** 公告内容 —— toggle 打开后印在加长的小票上（空 = 占位文案）。 */
  notice?: string
  /**
   * 票纸**压在别的卡片上**吗（调用方量出来的）。
   * ⚠️ 压着东西时阴影要加深一档 —— 不然纸看着像贴在卡片上，没有"浮起来"的感觉。
   */
  float?: boolean
  /** 外层类名。 */
  className?: string
}) {
  const bars = useMemo(() => fakeBars('fmh-ticket'), [])
  const no = ticketNo(now)

  // ⚠️ **默认关闭** —— 升级后界面长得和原来一样，打开才有加长小票。
  const [open, setOpen] = useState(false)
  // 展开吐公告时必然压住下方卡片，也算"浮起来"。
  const floating = open || float
  const noticeRef = useRef<HTMLDivElement>(null)
  // noticeH 是公告区（含分割线）完全展开的高度。
  //
  // ⚠️ **scrollHeight 不受 max-height 裁剪影响** ——
  //   收起状态（max-height: 0）下也能量出完整高度，
  //   所以打开的一瞬间就有准确的目标值可用。
  const [noticeH, setNoticeH] = useState(0)

  useLayoutEffect(() => {
    const el = noticeRef.current
    if (el) setNoticeH(el.scrollHeight)
  }, [notice])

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
    <div
      className={className}
      // ⚠️ **展开时的负 margin** —— 小票加长多少，就把下方内容往上拉多少，
      //   于是小票**盖在卡片上**而不是把卡片推下去。
      //   margin 与票内公告区的 max-height 用同一时长过渡 →
      //   "吐票"的同时卡片被逐渐盖住，两段动画完全同步。
      style={{
        marginBottom: open ? `${-noticeH}px` : 0,
        transition: 'margin-bottom 340ms ease',
      }}
    >
      {/* ── 外壳 ──
          ⚠️ **横向不留 padding** —— 内边距给里面的内容块，
            这样"出口"与"小票"的宽度都以同一个盒子为基准，
            才能保证出口比票宽。 */}
      <div
        ref={shellRef}
        className="relative z-0 rounded-[var(--r-lg)] border border-[var(--line)] bg-[var(--surface-2)]"
        style={{
          // ⚠️ **灰色轮廓描边** —— 环一圈细灰线，机器的轮廓在浅底上更立得住；
          //   叠在 shadow-2 上面，出口与票纸的层次也更分明。
          boxShadow:
            '0 0 0 1px color-mix(in srgb, var(--ink) 12%, transparent), var(--shadow-2)',
        }}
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

          {/* 底栏：公告标签 + toggle（真开关）在右下角 */}
          <div className="mt-3 flex items-end justify-end">
            <span className="mr-2 pb-px text-[9.5px] tracking-[0.08em] text-[var(--ink-3)]">
              公告小票
            </span>
            {/* toggle 槽 —— 凹陷的暗边 + 立体的胶囊旋钮。
                ⚠️ 旋钮**盖住的是当前状态的对侧**：关（左）露出 O、开（右）露出 I。 */}
            <button
              type="button"
              onClick={() => setOpen((v) => !v)}
              aria-pressed={open}
              title={open ? '收回公告小票' : '吐出公告小票'}
              className="relative h-[18px] w-[42px] shrink-0 cursor-pointer rounded-full"
              style={{
                background: 'var(--surface)',
                boxShadow:
                  'inset 0 1px 3px color-mix(in srgb, var(--ink) 28%, transparent), inset 0 -1px 0 color-mix(in srgb, var(--surface) 92%, black)',
              }}
            >
              <span
                className="absolute top-[2px] h-[14px] w-[18px] rounded-full"
                style={{
                  left: open ? 21 : 3,
                  transition: 'left 200ms ease',
                  background:
                    'linear-gradient(180deg, var(--surface) 0%, var(--surface-2) 100%)',
                  boxShadow:
                    '0 1px 2px color-mix(in srgb, var(--ink) 35%, transparent), inset 0 1px 0 color-mix(in srgb, white 55%, transparent)',
                }}
              />
              <span
                className="pointer-events-none absolute top-[3px] text-[7px] font-bold leading-[12px] text-[var(--ink-3)]"
                style={{ left: 4 }}
              >
                I
              </span>
              <span
                className="pointer-events-none absolute top-[3px] text-[7px] font-bold leading-[12px] text-[var(--ink-3)]"
                style={{ right: 4 }}
              >
                O
              </span>
            </button>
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
          // ⚠️ **两个状态都要有投影** ——
          //   默认长度：纸浮在卡片上方 14px，浅投影就能撑起层次；
          //   吐出 / 压卡时（floating）：投影加深加远，纸"悬"在卡片上空。
          boxShadow: floating
            ? '0 12px 28px -10px rgba(15, 23, 42, 0.32), 0 4px 12px -4px rgba(15, 23, 42, 0.18)'
            : '0 6px 18px -8px rgba(15, 23, 42, 0.2), 0 2px 6px -2px rgba(15, 23, 42, 0.12)',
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
          {/* ── 公告区（展开时吐出的加长段）──
              ⚠️ **在 rows 上方** —— 分割线的下方才是「运行时长」等数据行，
              分割线上方的空白票面印公告。
              ⚠️ 只用**内边距**不用外边距 —— scrollHeight 不含子元素 margin，
              用 margin 量出来的高度会偏小。 */}
          <div
            ref={noticeRef}
            aria-hidden={!open}
            style={{
              overflow: 'hidden',
              maxHeight: open ? noticeH : 0,
              opacity: open ? 1 : 0,
              transition: 'max-height 340ms ease, opacity 340ms ease',
            }}
          >
            <div className="whitespace-pre-wrap pb-2 font-[family-name:var(--mono)] text-[10.5px] leading-[16px] text-[var(--ink-2)]">
              {notice?.trim() ? notice : '（暂无公告）'}
            </div>
            {/* ⚠️ 分割线 —— 公告与运行数据之间。 */}
            <div className="border-t border-dashed border-[var(--line)]" />
          </div>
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
