import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { CheckCircle2, Download, ExternalLink, KeyRound, Lock } from 'lucide-react'
import { PageTitle } from '../components/Shell'
import {
  Button,
  Card,
  CardBody,
  CardHeader,
  Field,
  Input,
  Notice,
  PasswordInput,
  Select,
  Switch,
  cn,
} from '../components/ui'
import { useToast } from '../components/toast'
import type { Settings, UpdateCheckResult } from '../api/types'
import {
  useChangePassword,
  useCheckUpdate,
  useModels,
  useSaveSettings,
  useSettings,
} from '../api/client'

/**
 * 设置页。
 *
 * ⚠️ **「接入」卡片不在本页** —— 多 Key 与档位管理归「Key Hub」页
 *   （导航 group="系统"），因为 Key 的**创建、命名、轮换、删除**都在那里，
 *   档位也直接决定 Key 的限流行为；放两页会让同一件事改两处。
 *   本页只留**网关自身**的配置：探测、数据、密码。
 */

/**
 * 计划性调用列表的一个槽位。
 *
 * ⚠️ **两个必须** ——
 *
 *  ① 下拉框必须 `w-full` + 外层 `min-w-0`：`<select>` 的宽度默认由**最长选项**撑开，
 *     三个槽位并排时就会互相压住。
 *  ② 完整模型名必须在**输入框下方**弹出，且不能被卡片/窗口裁切 ——
 *     所以用 `position: fixed` + portal 到 body，而不是绝对定位在卡片里。
 */
function PlanSlot({
  index,
  value,
  models,
  onChange,
}: {
  index: number
  value: string
  models: { id: string }[]
  onChange: (v: string) => void
}) {
  const [tip, setTip] = useState<{ left: number; top: number; width: number; above: boolean } | null>(
    null,
  )

  function showTip(el: HTMLElement) {
    const r = el.getBoundingClientRect()
    const width = Math.min(Math.max(r.width, 240), Math.min(440, window.innerWidth - 24))
    const left = Math.max(12, Math.min(r.left, window.innerWidth - width - 12))
    const below = r.bottom + 8
    // 下方空间不够就翻到上方 —— 保证浮层永远可见。
    const above = below + 80 > window.innerHeight
    setTip({ left, top: above ? r.top - 8 : below, width, above })
  }

  return (
    <div
      className="min-w-0"
      onMouseEnter={(e) => showTip(e.currentTarget)}
      onMouseLeave={() => setTip(null)}
    >
      <Field
        label={`第 ${index + 1} 优先级`}
        hint={index === 0 ? '最先回落到的模型' : '上一级不可用时的下一选择'}
      >
        <Select
          className="w-full min-w-0"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          onFocus={(e) => showTip(e.currentTarget)}
          onBlur={() => setTip(null)}
          aria-label={`第 ${index + 1} 优先级模型`}
          title={value || undefined}
        >
          <option value="">不设</option>
          {models.map((m) => (
            <option key={m.id} value={m.id}>
              {m.id}
            </option>
          ))}
        </Select>
      </Field>
      {tip && value
        ? createPortal(
            <div
              className="pointer-events-none fixed z-[90] rounded-[var(--r-sm)] border border-[var(--line)] bg-[var(--surface)] px-3 py-2 shadow-[0_8px_24px_rgba(0,0,0,0.18)]"
              style={{
                left: tip.left,
                width: tip.width,
                top: tip.above ? undefined : tip.top,
                bottom: tip.above ? window.innerHeight - tip.top : undefined,
              }}
            >
              <div className="mb-1 text-[10.5px] tracking-wide text-[var(--ink-3)]">完整模型名</div>
              <div className="mono break-all text-[12px] leading-4 text-[var(--ink)]">{value}</div>
            </div>,
            document.body,
          )
        : null}
    </div>
  )
}

/** 设置页。 */
export function Settings() {
  const { data: settings } = useSettings()
  const { data: modelsData } = useModels()
  const save = useSaveSettings()

  // ⚠️ 本地草稿 —— 后台轮询**不覆盖**用户正在编辑的东西。
  const [draft, setDraft] = useState(settings)

  useEffect(() => {
    setDraft(settings)
  }, [settings])

  if (!draft) {
    return (
      <>
        <PageTitle title="设置" />
        <Card>
          <CardBody className="py-8 text-center text-[12.5px] text-[var(--ink-3)]">
            读取中…
          </CardBody>
        </Card>
      </>
    )
  }

  return (
    <>
      <PageTitle title="设置" />

      <div className="space-y-4">
        {/* ⚠️ **自动跨模型调用 + 管理密码并排** ——
            这两张卡都是"小配置"，各占一整行太浪费纵向空间。
            并排放，高度对齐，扫一眼就知道有两个开关。 */}
        <div className="grid gap-4 md:grid-cols-2 md:items-stretch">
          {/* 自动跨模型调用 */}
          <Card className="h-full">
            {/* ⚠️ **Toggle 放在卡片头** ——
                开关若排在 Field 下面，用户要往下扫才看到"这个卡片能开关"。
                放在标题右侧，一眼就知道这张卡在控制什么。 */}
            <CardHeader
              title="自动跨模型调用"
              actions={
                <Switch
                  checked={draft.autoModelSwitch}
                  onChange={(v) => {
                    setDraft({ ...draft, autoModelSwitch: v })
                    save.mutate({ autoModelSwitch: v })
                  }}
                  label="自动跨模型调用"
                />
              }
            />
            <CardBody>
              <div
                className={cn(
                  'text-[12.5px] leading-[19px]',
                  draft.autoModelSwitch
                    ? 'text-[var(--ink-2)]'
                    : 'text-[var(--ink-3)]',
                )}
              >
                <p>
                  {draft.autoModelSwitch
                    ? '当前模型限流或不可用时，自动改用其他可用模型。'
                    : '只重试当前模型。重试仍不行就直接报错，不换模型。'}
                </p>
                <p className="mt-1">
                  开启后的切换顺序：Kilo ↔ Zen（免密，不花你的额度），
                  两条都不行才用 OpenRouter。
                </p>
                {draft.autoModelSwitch ? (
                  <p className="mt-1 text-[var(--warn)]">
                    切到 OpenRouter 的那部分用你的 OpenRouter 额度。
                  </p>
                ) : null}
              </div>
            </CardBody>
          </Card>

          <ChangePasswordCard />
        </div>

        {/* 计划性调用列表 */}
        <Card>
          {/* ⚠️ **开关只在「自动跨模型调用」开着时可点** ——
              回落本身关闭时，槽位选什么都不参与切换，
              开关置灰就够了，不用把整张卡变灰 ——
              槽位仍然可以提前选好，之后打开回落直接生效。 */}
          <CardHeader
            title="计划性调用列表"
            description="开关开启后，请求模型失败时按这三个槽位的优先级依次回落；三个都不可用时，才回到模型池的原有回落规则。"
            actions={
              <Switch
                checked={draft.planModelsEnabled ?? false}
                disabled={!draft.autoModelSwitch}
                onChange={(v) => {
                  setDraft({ ...draft, planModelsEnabled: v })
                  save.mutate({ planModelsEnabled: v })
                }}
                label="计划性调用列表"
              />
            }
          />
          <CardBody>
            {!draft.autoModelSwitch ? (
              <Notice tone="warn">
                <div className="text-[12px]">
                  当前「自动跨模型调用」是关闭的 —— 计划性调用列表要等它开启后才参与切换顺序。
                </div>
              </Notice>
            ) : null}
            <div className="mt-3 grid gap-x-4 gap-y-2 md:grid-cols-3">
              {[0, 1, 2].map((i) => {
                const current = draft.planModels?.[i] ?? ''
                const enabledModels = (modelsData?.models ?? []).filter((m) => m.enabled)
                return (
                  <PlanSlot
                    key={i}
                    index={i}
                    value={current}
                    models={enabledModels}
                    onChange={(v) => {
                      const next = [0, 1, 2].map((j) =>
                        j === i ? v : (draft.planModels?.[j] ?? ''),
                      )
                      // ⚠️ 去掉空槽位再存 —— 后端按顺序回落，空串没意义。
                      const plan = next.filter((x) => x !== '')
                      setDraft({ ...draft, planModels: next })
                      save.mutate({ planModels: plan })
                    }}
                  />
                )
              })}
            </div>
            <div className="mt-2 text-[11.5px] leading-[18px] text-[var(--ink-3)]">
              只能从模型池里选。槽位按顺序回落；某个槽位的模型被禁用、车道关闭、探测不可用或在冷却时，会自动跳到下一级。下拉框里名称过长会截断，鼠标悬停可在下方看到完整模型名。
            </div>
          </CardBody>
        </Card>
        <Card>
          <CardHeader title="探测" />
          <CardBody className="divide-y divide-[var(--line-soft)]">
            <Field
              label="自动探测"
              hint="定期发一个最小请求，确认模型是不是真的可用。⚠ 探测会消耗上游额度 —— 每探一个模型就是一次真实推理。"
            >
              <Switch
                checked={draft.probeEnabled}
                onChange={(v) => {
                  setDraft({ ...draft, probeEnabled: v })
                  save.mutate({ probeEnabled: v })
                }}
                label="自动探测"
              />
            </Field>

            <Field
              label="探测间隔（分钟）"
              hint="太短会白白消耗额度，太长则状态不准。默认 10 分钟比较合适。"
            >
              <Input
                type="number"
                min={1}
                max={1440}
                value={draft.probeIntervalMin}
                onChange={(e) => {
                  const v = Number(e.target.value) || 10
                  setDraft({ ...draft, probeIntervalMin: v })
                }}
                onBlur={() => save.mutate({ probeIntervalMin: draft.probeIntervalMin })}
                className="w-32"
              />
            </Field>

            {/* ⚠️ **没有"每轮探测几个模型"** ——
                探测是**全量**的，每 10 分钟把每个免费模型都探一遍。
                批量这个概念已经不存在了 ——
                留着它会让人以为还在"少量多次"。 */}

            {/* ⚠️ **自适应批量** ——
                上游越拥挤，探得越少。
                高峰期继续按正常节奏探测就是拿额度去撞限流墙。 */}
            <Field
              label="探测批量自适应"
              hint={
                draft.adaptiveProbe
                  ? '开启：每轮最多探 8 个，按「上次探测最久远的优先」轮转，覆盖一圈后重新开始。'
                  : '关闭（默认）：每轮全量探测所有参与自动探测的模型，每轮数量固定、可预期。'
              }
            >
              <Switch
                checked={draft.adaptiveProbe}
                onChange={(v) => {
                  setDraft({ ...draft, adaptiveProbe: v })
                  save.mutate({ adaptiveProbe: v })
                }}
                label="探测批量自适应"
              />
            </Field>
          </CardBody>
        </Card>

        {/* ⚠️ **「关于」卡不写凭据细节** ——
            "所有推理 Key 都是 fmh- 前缀 + 40 位 hex"、
            "凭据加密密钥来自环境变量 FMH_SECRET_KEY" 这类内容
            属于**实现细节**：用户不需要知道 Key 的内部格式，
            也不需要知道密钥从哪来，界面上写这些反而诱导人把凭据当装饰看。

            「关于」只回答用户真会问的：数据存在哪、怎么备份。 */}
        <Card>
          <CardHeader title="数据" />
          <CardBody className="space-y-2 text-[12.5px] leading-[19px] text-[var(--ink-2)]">
            <div className="flex items-center gap-2">
              <KeyRound size={13} className="text-[var(--ink-3)]" />
              <span>所有设置、密钥和用量记录都存在数据目录里的一个文件里。</span>
            </div>
            <div className="text-[var(--ink-3)]">
              备份时连数据目录一起复制 —— 换 NAS 时不会有任何东西丢。
            </div>
          </CardBody>
        </Card>

        {/* ⚠️ **检查更新** ——
            问 GitHub 有没有新版本。走**后端**查：GitHub 的 API 不给
            任意来源发 CORS 头，浏览器直连会被拦；管理台没有外网时
            后端配的代理出口才有用。 */}
        <UpdateCard />
      </div>
    </>
  )
}

/** 「检查更新」卡片。 */
function UpdateCard() {
  const check = useCheckUpdate()
  const toast = useToast()
  const [result, setResult] = useState<UpdateCheckResult | null>(null)

  async function doCheck() {
    setResult(null)
    try {
      const res = await check.mutateAsync()
      setResult(res)
      if (res.updateAvailable) {
        toast.ok(`有新版本：${res.latest}`)
      } else if (res.error) {
        toast.bad('检查失败')
      } else {
        toast.ok('已是最新版本')
      }
    } catch (e) {
      setResult({ current: '', updateAvailable: false, error: (e as Error).message })
    }
  }

  return (
    <Card>
      <CardHeader
        title="检查更新"
        actions={
          <Button
            size="sm"
            variant="secondary"
            onClick={doCheck}
            disabled={check.isPending}
          >
            {check.isPending ? '检查中…' : '检查'}
          </Button>
        }
      />
      <CardBody className="space-y-2 text-[12.5px] leading-[19px] text-[var(--ink-2)]">
        {result?.updateAvailable ? (
          <>
            <div className="flex items-center gap-2">
              <Download size={13} className="text-[var(--accent)]" />
              <span>
                新版本 <b>{result.latest}</b> 可用（当前 {result.current}）
              </span>
            </div>
            {result.notes ? (
              <div className="whitespace-pre-wrap rounded-[var(--r-sm)] border border-[var(--line)] bg-[var(--surface-2)] px-3 py-2 text-[11.5px] text-[var(--ink-3)]">
                {result.notes}
              </div>
            ) : null}
            {result.url ? (
              <a
                href={result.url}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-[var(--accent)] hover:underline"
              >
                <ExternalLink size={12} />
                打开发布页
              </a>
            ) : null}
          </>
        ) : result?.error ? (
          <>
            <div className="text-[var(--ink-3)]">检查失败：{result.error}</div>
            {/* ⚠️ **国内最常见的原因是"这台机器出不去"** ——
                出口代理页能配代理，但检查更新走的是同一条出口，
                代理不通这里就查不到。给一句可操作的提示，
                免得用户在设置页反复点。 */}
            <div className="text-[11.5px] text-[var(--ink-3)]">
              国内网络下多半是出不去：去「出口代理」页确认代理连通，或稍后再试。
            </div>
          </>
        ) : result ? (
          <div className="flex items-center gap-2">
            <CheckCircle2 size={13} className="text-[var(--ok)]" />
            <span>
              已是最新版本（{result.current}）
            </span>
          </div>
        ) : (
          <div className="text-[var(--ink-3)]">
            检查 GitHub 上有没有比当前版本新的发布。
          </div>
        )}
      </CardBody>
    </Card>
  )
}

/** 密码最少几位（必须与后端 `auth.MinPasswordLen` 一致）。 */
const MIN_PASSWORD_LEN = 8

/**
 * 「修改密码」卡片。
 *
 * ⚠️ **卡片里不放输入框** ——
 *   三个密码框直接摊在卡片里会把这张卡撑得很高，
 *   跟左边的「路由」卡**高度对不上**（右边多出一大截空白）。
 *
 *   所以卡片只放**说明** + 右下角一个「修改密码」按钮，
 *   点击后**弹窗**里才出现输入框。
 *
 *   这样同时满足：
 *     ① 两张卡**高度一致**，并排看着齐整；
 *     ② 密码框**不占空间**（不用的时候看不见）；
 *     ③ 改密码是**低频操作** —— 不该在主界面上摆三个输入框。
 */
function ChangePasswordCard() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Card className="h-full">
        <CardHeader title="修改密码" />
        <CardBody className="flex flex-col">
          <div className="text-[12.5px] leading-[19px] text-[var(--ink-2)]">
            <div className="font-medium text-[var(--ink)]">管理台密码</div>
            <p className="mt-1">
              密码只管这个管理台。Agent 调用的是 Key Hub 里的 Key，与密码互不相干。
            </p>
            <p className="mt-1 text-[var(--ink-3)]">
              改完密码会退出所有管理会话 —— 请用新密码重新登录。
            </p>
          </div>
          {/* ⚠️ **按钮靠右下角** —— 跟左边的卡视觉重心一致。 */}
          <div className="mt-auto flex justify-end pt-3">
            <Button size="sm" onClick={() => setOpen(true)}>
              <Lock size={13} />
              修改密码
            </Button>
          </div>
        </CardBody>
      </Card>

      {open ? <ChangePasswordDialog onClose={() => setOpen(false)} /> : null}
    </>
  )
}

/**
 * 修改密码的弹窗。
 *
 * ⚠️ 改完密码**所有管理会话都会失效**（后端行为）——
 *   所以要明确告诉用户"改完要重新登录"。
 */
function ChangePasswordDialog({ onClose }: { onClose: () => void }) {
  const change = useChangePassword()
  const toast = useToast()
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')

  const tooShort = next.length > 0 && next.length < MIN_PASSWORD_LEN
  const mismatch = confirm.length > 0 && next !== confirm
  const canSubmit =
    current.length > 0 && next.length >= MIN_PASSWORD_LEN && next === confirm && !change.isPending

  async function submit() {
    try {
      await change.mutateAsync({ current, new: next, confirm })
      toast.ok('密码已修改 —— 请用新密码重新登录')
      onClose()
    } catch (e) {
      toast.bad((e as Error).message)
    }
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/45 px-4"
      onClick={(e) => {
        // ⚠️ **点遮罩关闭** —— 跟常见的弹窗行为一致。
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="w-full max-w-sm">
        <Card>
          <CardHeader title="修改密码" />
          <CardBody className="space-y-3">
            {change.isError ? (
              <Notice tone="bad">
                <div className="text-[12px]">{(change.error as Error).message}</div>
              </Notice>
            ) : null}

            <Field label="当前密码">
              <PasswordInput
                value={current}
                onChange={(e) => setCurrent(e.target.value)}
                autoComplete="current-password"
                aria-label="当前密码"
                autoFocus
              />
            </Field>

            <Field
              label="新密码"
              hint={`至少 ${MIN_PASSWORD_LEN} 位`}
              error={tooShort ? `还差 ${MIN_PASSWORD_LEN - next.length} 位` : ''}
            >
              <PasswordInput
                value={next}
                onChange={(e) => setNext(e.target.value)}
                autoComplete="new-password"
                aria-label="新密码"
              />
            </Field>

            <Field label="确认新密码" error={mismatch ? '两次输入不一致' : ''}>
              <PasswordInput
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && canSubmit) submit()
                }}
                autoComplete="new-password"
                aria-label="确认新密码"
              />
            </Field>

            <div className="flex items-center justify-end gap-2 pt-1">
              <Button variant="secondary" onClick={onClose}>
                取消
              </Button>
              <Button disabled={!canSubmit} onClick={submit}>
                <Lock size={13} />
                {change.isPending ? '提交中…' : '修改密码'}
              </Button>
            </div>
          </CardBody>
        </Card>
      </div>
    </div>
  )
}
