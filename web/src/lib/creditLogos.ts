import type { ProviderId } from '../api/credit'

/**
 * 各渠道的 logo。
 *
 * ⚠️ **路径是 public/ 下的** ——
 *   Vite 把 `web/public/` 原样拷到产物根目录，
 *   所以开发时是 `/credit-logos/x.png`，打包后也一样。
 *
 * ⚠️ **图片是统一裁过的 1:1 圆角方块（256px）** ——
 *   官方素材有的是矢量、有的只有 48×48 的 favicon，
 *   直接用会大小不一、深色主题下看不见。
 *   这里统一成同一个规格。
 */
export const CREDIT_LOGOS: Record<ProviderId, string> = {
  qoder: '/credit-logos/qoder.png',
  qodercn: '/credit-logos/qodercn.png',
  trae: '/credit-logos/trae.png',
  minimax: '/credit-logos/minimax.png',
}

/**
 * Qoder 中国版与国际版**共用同一个官方图标**（官网上是同一份）。
 *
 * ⚠️ 所以中国版要**加一个角标**区分 —— 否则界面上两个图标一模一样，
 *   用户分不清自己加的是哪个渠道。
 */
export const CREDIT_LOGO_BADGE: Partial<Record<ProviderId, string>> = {
  qodercn: 'CN',
}
