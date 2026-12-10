import { useEffect, useMemo, useState } from 'react'
import { Check, Copy, X } from 'lucide-react'
import { PageTitle } from '../components/Shell'
import { Card, CardBody, CardHeader, Badge, Button, cn } from '../components/ui'
import { CopyField } from '../components/common'
import { RuntimeTicket } from '../components/RuntimeTicket'
import { copyToClipboard } from '../lib/clipboard'
import { CREDIT_LOGOS, CREDIT_LOGO_BADGE } from '../lib/creditLogos'
import { useKeys, useRefreshBalances, useStatus } from '../api/client'
import type { ProviderId } from '../api/credit'

/**
 * 格式化积分数量。
 *
 * ⚠️ **小数要保留** —— 额度可能是 12.5 这种；
 *   四舍五入到整数会让人以为"用光了"或"还很多"。
 * ⚠️ **超过 1000 用千分位** —— 几万积分不带分隔符很难读。
 */
function formatPoints(n: number): string {
  if (!Number.isFinite(n)) return '—'
  const rounded = Math.round(n * 100) / 100
  const s = Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(2)
  const [int, dec] = s.split('.')
  const withSep = int.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
  return dec ? `${withSep}.${dec}` : withSep
}

/** 各个 Agent 工具的接入片段。 */
interface Target {
  key: string
  label: string
  /** 配置片段的生成器。 */
  snippet: (baseURL: string, key: string) => string
  /** 额外说明。 */
  note?: string
}

/**
 * 目标工具列表。
 *
 * ⚠️ 顺序按"在 NAS 场景下最常用来着"排。
 */
const targets: Target[] = [
  {
    key: 'claude-code',
    label: 'Claude Code',
    snippet: (base, key) =>
      `export ANTHROPIC_BASE_URL="${base}"\n` +
      `export ANTHROPIC_AUTH_TOKEN="${key}"`,
    note: 'Claude Code 读 ANTHROPIC_BASE_URL 与 ANTHROPIC_AUTH_TOKEN。',
  },
  {
    key: 'opencode',
    label: 'OpenCode',
    snippet: (base, key) =>
      `export OPENAI_BASE_URL="${base}"\n` +
      `export OPENAI_API_KEY="${key}"`,
    note: '在 opencode.json 里把 provider 指向这个地址也行。',
  },
  {
    key: 'cline',
    label: 'Cline',
    snippet: (base, key) =>
      `{\n` +
      `  "provider": "openai-compatible",\n` +
      `  "openAiBaseUrl": "${base}",\n` +
      `  "openAiApiKey": "${key}"\n` +
      `}`,
  },
  {
    key: 'aider',
    label: 'Aider',
    snippet: (base, key) =>
      `export OPENAI_API_BASE="${base}"\n` +
      `export OPENAI_API_KEY="${key}"\n` +
      `export OPENAI_MODEL="zen/minimax-m3.1-flash-free"`,
  },
  {
    key: 'continue',
    label: 'Continue',
    snippet: (base, key) =>
      `{\n` +
      `  "models": [{\n` +
      `    "title": "Free Model House",\n` +
      `    "provider": "openai",\n` +
      `    "model": "zen/minimax-m3.1-flash-free",\n` +
      `    "apiBase": "${base}",\n` +
      `    "apiKey": "${key}"\n` +
      `  }]\n` +
      `}`,
  },
  {
    key: 'curl',
    label: 'curl',
    snippet: (base, key) =>
      `curl ${base}/chat/completions \\\n` +
      `  -H "Authorization: Bearer ${key}" \\\n` +
      `  -H "Content-Type: application/json" \\\n` +
      `  -d '{\n` +
      `    "model": "zen/minimax-m3.1-flash-free",\n` +
      `    "messages": [{"role": "user", "content": "你好"}]\n` +
      `  }'`,
    note: '直接看网关怎么被调用。',
  },
]

/** 快速接入页 —— 首屏。 */
export function QuickStart() {
  const { data: keys, isLoading: keysLoading } = useKeys(false)
  const { data: status } = useStatus()
  const [active, setActive] = useState(targets[0].key)
  const [revealed, setRevealed] = useState(false)
  const { data: fullKeys } = useKeys(revealed)

  // ⚠️ **每次打开首页刷新一次积分** ——
  //
  //	后台每 10 分钟刷一次余额，但用户可能刚在别处用掉了积分，
  //	回来看首页却还是旧的数字 —— 打开时立刻查一次，数字才跟得上直觉。
  //
  //	⚠️ **只查余额** —— 不产生推理请求、不消耗额度；
  //	也**不刷新凭据**（那是另一件事，会动令牌）。
  //
  //	⚠️ **组件挂载时触发一次** —— 从别的页切回首页会重新挂载，
  //	于是"每次打开首页"都成立；页面停留期间不重复刷（15 秒轮询够了）。
  const refreshBalances = useRefreshBalances()
  useEffect(() => {
    refreshBalances.mutate()
    // ⚠️ 有意只依赖挂载 —— 依赖 mutate 会每次渲染都触发。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // ⚠️ **用浏览器的实际地址**算 base URL ——
  // 用户是通过 NAS-IP 访问的，写死 localhost 是错的。
  const origin = useMemo(() => window.location.origin, [])
  const baseURL = `${origin}/v1`

  const lanKey = revealed ? (fullKeys?.lan.value ?? '') : (keys?.lan.hint ?? '')

  const activeTarget = targets.find((t) => t.key === active) ?? targets[0]
  const snippet = activeTarget.snippet(baseURL, lanKey)

  // ⚠️ **条形码内容** —— "这台机器是谁、在哪、什么版本"。
  //
  //	扫出来能直接对上号：贴到设备标签上，看到条码就知道是哪个网关。
  //	只放机器能读的东西（地址 + 版本），不放凭据。
  const ticketValue = useMemo(
    () => `${origin.replace(/^https?:\/\//, '')} v${status?.version ?? '?'}`,
    [origin, status?.version],
  )

  return (
    <>
      <PageTitle
        title="快速接入"
        description="把免费模型接进你的 Agent，只需要两步。"
      />

      <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_320px]">
        <div className="min-w-0 space-y-4">
          {/* ① 地址与默认 Key */}
          <Card>
            <CardHeader
              title="① 地址与 API Key"
              description="你的 Agent 需要这两样。"
            />
            <CardBody className="space-y-3">
              <div>
                <div className="mb-1.5 text-[12.5px] font-medium text-[var(--ink-2)]">
                  Base URL
                </div>
                <CopyField value={baseURL} masked={false} />
              </div>
              <div>
                <div className="mb-1.5 flex items-center gap-2 text-[12.5px] font-medium text-[var(--ink-2)]">
                  默认 Key
                  <Badge tone="zen">免额度</Badge>
                </div>
                {keysLoading ? (
                  <div className="text-[12.5px] text-[var(--ink-3)]">读取中…</div>
                ) : (
                  <CopyField
                    value={lanKey}
                    masked
                    allowReveal={false}
                    // ⚠️ **受控** —— 显示状态由页面持有，
                    //   因为要显示完整 Key 就得**重新请求**后端（?reveal=1）。
                    //   不受控的话，组件会把拿到的明文又打回指纹。
                    revealed={revealed}
                    // ⚠️ **打码时点复制必须复制完整 Key** ——
                    //   `value` 在打码时是**指纹**（fmh-ada6…179e），
                    //   不是 Key 本体。这里现取完整值进剪贴板，
                    //   明文不进 DOM。
                    getFullValue={async () => {
                      const res = await fetch('/api/keys?reveal=1', {
                        credentials: 'include',
                      })
                      const body = await res.json()
                      if (!res.ok) throw new Error('取完整值失败')
                      const lan = body?.lan?.value ?? ''
                      if (!lan) throw new Error('取完整值失败')
                      return lan as string
                    }}
                  />
                )}
                <div className="mt-1.5 flex items-center gap-2">
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => setRevealed((v) => !v)}
                  >
                    {revealed ? '隐藏完整 Key' : '显示完整 Key'}
                  </Button>
                  <span className="text-[11.5px] text-[var(--ink-3)]">
                    {revealed
                      ? '⚠ 完整 Key 已显示 —— 别截图'
                      : '默认打码，避免投屏泄露'}
                  </span>
                </div>
              </div>
            </CardBody>
          </Card>

          {/* ② 选工具 */}
          <Card>
            <CardHeader
              title="② 选一个你的工具"
              description="复制整段配置，粘进对应工具的设置里。"
            />
            <CardBody>
              <div className="mb-3 flex flex-wrap gap-1.5">
                {targets.map((t) => (
                  <button
                    key={t.key}
                    onClick={() => setActive(t.key)}
                    className={cn(
                      // ⚠️ 触屏上要够高 —— 29px 的按钮点不准。
                      'fmh-touchable rounded-[var(--r-sm)] border px-2.5 py-1 text-[12.5px]',
                      'transition-colors duration-150',
                      active === t.key
                        ? 'border-[var(--accent-line)] bg-[var(--accent-soft)] font-medium text-[var(--accent)]'
                        : 'border-[var(--line)] bg-[var(--surface)] text-[var(--ink-2)] hover:bg-[var(--surface-hover)]',
                    )}
                  >
                    {t.label}
                  </button>
                ))}
              </div>

              <SnippetBlock text={snippet} />

              {activeTarget.note ? (
                <div className="mt-2 text-[12px] text-[var(--ink-3)]">{activeTarget.note}</div>
              ) : null}
            </CardBody>
          </Card>

          {/* ③ 积分额度 ——
              放在左栏「选工具」下方，与它同宽。
              ⚠️ **大卡内嵌小卡** —— 每个渠道一张小卡（带 logo），
              四个渠道平铺；比一堆文字行更好认。
              ⚠️ **单位不合并** —— 不同渠道的「1,000」不是一种东西，
              所以每渠道一张卡，不做跨渠道汇总。 */}
          {status?.creditDaily && status.creditDaily.length > 0 ? (
            <Card>
              <CardHeader
                title="积分额度"
                description="今天花了多少、还剩多少 —— 自己的账号，自己的额度。"
              />
              <CardBody>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  {status.creditDaily.map((c) => (
                    <div
                      key={c.provider}
                      className="rounded-[var(--r-md)] border border-[var(--line)] bg-[var(--surface-2)] p-3"
                    >
                      <div className="flex items-center gap-2">
                        <span className="relative shrink-0">
                          <img
                            src={CREDIT_LOGOS[c.provider as ProviderId]}
                            alt={c.providerName}
                            className="h-7 w-7 rounded-[6px]"
                            loading="lazy"
                          />
                          {CREDIT_LOGO_BADGE[c.provider as ProviderId] ? (
                            <span className="absolute -bottom-1 -right-1 rounded-[3px] bg-[var(--accent)] px-[3px] text-[8px] font-semibold leading-[12px] text-white">
                              {CREDIT_LOGO_BADGE[c.provider as ProviderId]}
                            </span>
                          ) : null}
                        </span>                        <span className="truncate text-[12.5px] font-medium text-[var(--ink-2)]">
                          {c.providerName}
                        </span>
                      </div>

                      {c.known ? (
                        <div className="mt-2.5 space-y-1">
                          <div className="flex items-baseline justify-between">
                            <span className="text-[11.5px] text-[var(--ink-3)]">剩余</span>
                            <span className="tnum text-[13.5px] font-semibold text-[var(--ink)]">
                              {formatPoints(c.remaining)}
                              {c.unit ? (
                                <span className="ml-1 text-[11px] font-normal text-[var(--ink-3)]">
                                  {c.unit}
                                </span>
                              ) : null}
                            </span>
                          </div>
                          <div className="flex items-baseline justify-between">
                            <span className="text-[11.5px] text-[var(--ink-3)]">今日消耗</span>
                            <span className="tnum text-[12.5px] font-medium text-[var(--warn)]">
                              {formatPoints(c.usedToday)}
                              {c.unit ? (
                                <span className="ml-1 text-[10.5px] font-normal text-[var(--ink-3)]">
                                  {c.unit}
                                </span>
                              ) : null}
                            </span>
                          </div>
                          {c.total > 0 ? (
                            <div className="flex items-baseline justify-between">
                              <span className="text-[11.5px] text-[var(--ink-3)]">总额</span>
                              <span className="tnum text-[11.5px] text-[var(--ink-3)]">
                                {formatPoints(c.total)}
                              </span>
                            </div>
                          ) : null}
                        </div>
                      ) : (
                        <div className="mt-2.5 text-[11.5px] text-[var(--ink-3)]">
                          {c.accounts > 0 ? '余额未知' : '还没有账号'}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              </CardBody>
            </Card>
          ) : null}
        </div>

        {/* 侧栏：状态速览 */}
        {/* ⚠️ **flex column** —— 小票用 mt-auto 沉到最底，
            两栏的下沿（积分额度 vs 小票）就对齐了。 */}
        <div className="flex flex-col gap-4">
          <Card>
            <CardHeader title="现在有什么" />
            <CardBody className="space-y-3">
              <div className="flex items-baseline justify-between">
                <span className="text-[12.5px] text-[var(--ink-3)]">模型池</span>
                <span className="tnum text-[15px] font-semibold text-[var(--ink)]">
                  {status?.modelCount ?? '…'}
                </span>
              </div>
              <div className="flex items-baseline justify-between">
                <span className="text-[12.5px] text-[var(--ink-3)]">可用模型</span>
                <span className="tnum text-[15px] font-semibold text-[var(--ok)]">
                  {status?.availableModels ?? '…'}
                </span>
              </div>

              <div className="border-t border-[var(--line-soft)] pt-3">
                <div className="mb-1.5 text-[12.5px] font-medium text-[var(--ink-2)]">
                  上游源
                </div>
                {(status?.lanes ?? []).map((lane) => (
                  <div key={lane.id} className="mb-1.5 flex items-center gap-2 text-[12.5px]">
                    {/* ⚠️ **指示灯** ——
                        开着且就绪 = 亮色绿 + 光晕 + 闪烁；
                        关着或没就绪 = 浅灰，不闪。

                        别用 `--ok`（#047857 墨绿）——
                        6px 的墨绿点落在奶油底上看着就是灰点，
                        分不出"开着"还是"关着"。 */}
                    <span
                      className={cn(
                        'h-1.5 w-1.5 shrink-0 rounded-full',
                        !lane.enabled
                          ? 'fmh-lamp-off'
                          : lane.ready
                            ? 'fmh-lamp-on'
                            : 'fmh-lamp-off',
                      )}
                      title={
                        !lane.enabled
                          ? `${lane.name}：已关闭`
                          : lane.ready
                            ? `${lane.name}：运行中`
                            : `${lane.name}：已启用但未就绪`
                      }
                    />
                    <span
                      className={cn(
                        lane.enabled ? 'text-[var(--ink-2)]' : 'text-[var(--ink-3)] line-through',
                      )}
                    >
                      {lane.name}
                    </span>
                    <span className="tnum ml-auto text-[var(--ink-3)]">
                      {lane.enabled ? `${lane.modelCount} 模型` : '已关闭'}
                    </span>
                  </div>
                ))}
              </div>
            </CardBody>
          </Card>

          <Card>
            <CardHeader title="模型怎么写" />
            <CardBody>
              <div className="space-y-2 text-[12.5px] leading-[19px] text-[var(--ink-2)]">
                <div>
                  模型名用 <code className="mono">车道/模型</code> 的形式：
                </div>
                <div className="mono rounded-[var(--r-sm)] bg-[var(--surface-2)] px-2 py-1.5 text-[12px]">
                  zen/minimax-m3.1-flash-free
                  <br />
                  openrouter/deepseek/deepseek-r1:free
                </div>
                <div className="text-[var(--ink-3)]">
                  也可以只写模型名，网关会自动找到它所在的车道；
                  但两个车道有同名模型时必须写全名。
                </div>
              </div>
            </CardBody>
          </Card>

          {/* ⚠️ **运行信息小票** —— 没有标题，是一块贴在状态板上的小票。
              条形码装的是"这台机器是谁、在哪、什么版本"，
              扫出来能对上号（贴到设备标签上用）。
              ⚠️ **mt-auto** —— 沉到右栏最底，与左栏「积分额度」下沿对齐。 */}
          <RuntimeTicket
            className="mt-auto"
            startedAt={status?.startedAt}
            egressIp={status?.egress?.ip}
            egressCountry={status?.egress?.country}
            totalRequests={status?.usage?.requests}
            lastProbeAt={status?.lastProbeAt}
            barcodeValue={ticketValue}
          />
        </div>
      </div>
    </>
  )
}

/** 带复制按钮的代码块。 */
function SnippetBlock({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  const [failed, setFailed] = useState(false)

  async function copy() {
    // ⚠️ 用 copyToClipboard —— navigator.clipboard 在 HTTP 下不可用。
    const ok = await copyToClipboard(text)
    if (!ok) {
      setFailed(true)
      setTimeout(() => setFailed(false), 2400)
      return
    }
    setCopied(true)
    setTimeout(() => setCopied(false), 1400)
  }

  return (
    <div className="relative">
      <pre
        className="overflow-x-auto rounded-[var(--r-sm)] border border-[var(--line)] bg-[var(--surface-2)] px-3 py-2.5 font-[family-name:var(--mono)] text-[12px] leading-[19px] text-[var(--ink)]"
        style={{ scrollbarWidth: 'thin' }}
      >
        {text}
      </pre>
      <Button
        size="sm"
        variant="secondary"
        onClick={copy}
        className="absolute right-2 top-2"
        aria-label="复制配置"
        title={copied ? '已复制' : failed ? '复制失败 —— 请手动选中复制' : '复制'}
      >
        {copied ? (
          <Check size={13} className="text-[var(--ok)]" />
        ) : failed ? (
          <>
            <X size={13} className="text-[var(--bad)]" />
            复制失败
          </>
        ) : (
          <>
            <Copy size={13} />
            复制
          </>
        )}
      </Button>
    </div>
  )
}
