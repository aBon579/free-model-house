import { useMemo } from 'react'
import { encode39, START_STOP_LEN } from './barcode39'

/**
 * **Code 39 条形码**（纯 CSS 绘制，无依赖）。
 *
 * ⚠️ **内容是给机器读的** —— 人眼不该靠它读信息；
 *   下面另有一行等宽文字，人可以直接看。
 */
export function Barcode({
  value,
  className,
  height = 44,
}: {
  /** 条形码里的内容。 */
  value: string
  className?: string
  height?: number
}) {
  const modules = useMemo(() => encode39(value), [value])

  // ⚠️ **字符间分隔的位置** ——
  //   Code 39 的结构：起始符(9 位) + 每个字符(9 位) + 结束符(9 位)。
  //   所以字符的边界在 9, 18, 27 …（每 9 位一个）。
  //   漏了分隔空隙，扫码枪会把相邻字符连起来读错。
  const charBoundaries = new Set<number>()
  for (let i = START_STOP_LEN; i < modules.length - START_STOP_LEN; i += 9) {
    charBoundaries.add(i)
  }

  return (
    <div
      className={className}
      role="img"
      aria-label={`条形码：${value}`}
      title={value}
    >
      <div className="flex w-full items-stretch" style={{ height }} aria-hidden>
        {modules.split('').map((m, i) => (
          <span
            key={i}
            style={{
              width: m === '1' ? '3px' : '1px',
              background: 'var(--ink)',
              marginRight: charBoundaries.has(i + 1) ? '1px' : 0,
            }}
          />
        ))}
      </div>
    </div>
  )
}
