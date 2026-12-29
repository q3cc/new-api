/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
// ============================================================================
// Wallet Type Definitions
// ============================================================================

/**
 * Generic API response
 */
export interface ApiResponse<T = unknown> {
  success?: boolean
  message?: string
  data?: T
}

/**
 * Standard API response types
 */
export type TopupInfoResponse = ApiResponse<TopupInfo>
export type RedemptionResponse = ApiResponse<number> & {
  redemption?: {
    type: 'balance' | 'subscription'
    plan_id?: number
    plan_title?: string
    subscription_id?: number
    start_time?: number
    end_time?: number
  }
}
export type AmountResponse = ApiResponse<string>
export type PaymentResponse = ApiResponse<Record<string, unknown>> & {
  url?: string
}

/** A mapi payment: the gateway returned a code to render in place. */
export type EpayMapiPayment = {
  trade_no: string
  qrcode?: string
  pay_url?: string
  url_scheme?: string
}

export type TopUpStatusResponse = ApiResponse<{
  trade_no: string
  status: string
  amount: number
  money: number
}>
export type PaymentQueryResponse = ApiResponse<{
  trade_no: string
  status: TopupStatus
  /** The stored order still waits for payment, even when shown as expired */
  awaiting_payment?: boolean
}>
export type StripePaymentResponse = ApiResponse<{ pay_link: string }>
export type AffiliateCodeResponse = ApiResponse<string>
export type AffiliateTransferResponse = ApiResponse

export type AffiliateRebateStatus =
  | 'pending'
  | 'review'
  | 'confirmed'
  | 'rejected'

/** A rebate earned from a paid order of an invited user. */
export interface AffiliateRebate {
  id: number
  invitee_id: number
  /** The invitee's username with all but its first and last character hidden. */
  invitee_name: string
  source: 'topup' | 'subscription'
  base_quota: number
  rate_bps: number
  quota: number
  status: AffiliateRebateStatus
  /** Message key translated by the console. */
  reason: string
  confirm_at: number
  confirmed_at: number
  created_at: number
}

export interface AffiliateRebatesData {
  /** Whether rebates are on and payment compliance is confirmed. */
  enabled: boolean
  rate_percent: number
  confirm_days: number
  /** Rebates still confirming or held for review. */
  pending_quota: number
  page: {
    page: number
    page_size: number
    total: number
    items: AffiliateRebate[]
  }
}
export type AffiliateRebatesResponse = ApiResponse<AffiliateRebatesData>

export type GiftQuotaSource =
  | 'registration'
  | 'topup'
  | 'affiliate'
  | 'lottery'
  | 'checkin'
  | 'redemption'
  | 'admin'

/** Free credit the platform has put into a wallet, by where it came from */
export interface GiftQuotaSummary {
  total: number
  items: { source: GiftQuotaSource; quota: number }[]
}
export type GiftQuotaResponse = ApiResponse<GiftQuotaSummary>

/** A top-up promotion tier, in top-up amount units */
export interface TopUpPromotionTier {
  amount: number
  bonus_percent: number
  /** The bonus held in all once this tier is reached */
  bonus: number
}

/** The caller's standing in the running top-up promotion */
export interface TopUpPromotionProgress {
  active: boolean
  name?: string
  start_time?: number
  end_time?: number
  tiers?: TopUpPromotionTier[]
  /** Paid top-ups in the period, in top-up amount units */
  paid_amount: number
  /** Gift credit the promotion has granted, in top-up amount units */
  bonus_amount: number
}
export type TopUpPromotionResponse = ApiResponse<TopUpPromotionProgress>
export type CreemPaymentResponse = ApiResponse<{ checkout_url: string }>
export type WaffoPaymentResponse = ApiResponse<
  { payment_url?: string } | string
>
export type WaffoPancakePaymentResponse = ApiResponse<
  | {
      checkout_url?: string
      session_id?: string
      expires_at?: number | string
      order_id?: string
      // Self-service session token + expiry — surfaced by the backend so
      // future flows (refund / cancel from new-api's own UI) can use them
      // without re-issuing checkout. Not consumed by the current handler.
      token?: string
      token_expires_at?: number | string
    }
  | string
>

/**
 * Creem product configuration
 */
export interface CreemProduct {
  /** Product display name */
  name: string
  /** Creem product ID */
  productId: string
  /** Product price */
  price: number
  /** Quota amount to credit */
  quota: number
  /** Currency (USD or EUR) */
  currency: 'USD' | 'EUR'
}

/**
 * Creem payment request
 */
export interface CreemPaymentRequest {
  /** Creem product ID */
  product_id: string
  /** Payment method identifier */
  payment_method: 'creem'
}

/**
 * Payment method configuration
 */
export interface PaymentMethod {
  /** Stable server-issued selector for the configured payment binding. */
  id?: string
  /** Display name of payment method */
  name: string
  /** Payment method type identifier */
  type: string
  /** Legacy optional color for UI display */
  color?: string
  /** Minimum topup amount for this payment method */
  min_topup?: number
  /** The endpoint renders a payment code in the console instead of a gateway page. */
  mapi?: 'true' | 'false' | boolean
  /** Optional react-icons component name or safe icon URL */
  icon?: string
}

/**
 * Waffo payment method configuration
 */
export interface WaffoPayMethod {
  /** Display name of payment method */
  name: string
  /** Optional icon path */
  icon?: string
  /** Waffo pay method type */
  payMethodType?: string
  /** Waffo pay method name */
  payMethodName?: string
}

/**
 * Topup configuration information
 */
export interface TopupInfo {
  /** Whether online topup is enabled */
  enable_online_topup: boolean
  /** Recheck availability even when all limited services are hidden. */
  epay_daily_limit_enabled?: boolean
  /** Whether Stripe topup is enabled */
  enable_stripe_topup: boolean
  /** Available payment methods */
  pay_methods: PaymentMethod[]
  /** Minimum topup amount for online topup */
  min_topup: number
  /** Minimum topup amount for Stripe */
  stripe_min_topup: number
  /** Preset amount options */
  amount_options: number[]
  /** Discount rates by amount */
  discount: Record<number, number>
  /** Optional topup link for purchasing codes */
  topup_link?: string
  /** Whether Creem topup is enabled */
  enable_creem_topup?: boolean
  /** Available Creem products */
  creem_products?: CreemProduct[]
  /** Whether Waffo topup is enabled */
  enable_waffo_topup?: boolean
  /** Available Waffo payment methods */
  waffo_pay_methods?: WaffoPayMethod[]
  /** Minimum topup amount for Waffo */
  waffo_min_topup?: number
  /** Whether Waffo Pancake topup is enabled */
  enable_waffo_pancake_topup?: boolean
  /** Minimum topup amount for Waffo Pancake */
  waffo_pancake_min_topup?: number
  /** Whether redemption code usage is enabled */
  enable_redemption?: boolean
  /** Whether compliance confirmation has been completed */
  payment_compliance_confirmed?: boolean
  /** Current compliance terms version */
  payment_compliance_terms_version?: string
}

/**
 * Preset amount option with optional discount
 */
export interface PresetAmount {
  /** Preset amount value */
  value: number
  /** Optional discount rate (0-1) */
  discount?: number
}

/**
 * Redemption code request
 */
export interface RedemptionRequest {
  /** Redemption code key */
  key: string
}

/**
 * Payment request parameters
 */
export interface PaymentRequest {
  /** Topup amount */
  amount: number
  /** Payment method identifier */
  payment_method: string
}

/**
 * Waffo payment request parameters
 */
export interface WaffoPaymentRequest {
  /** Topup amount */
  amount: number
  /** Optional server-side Waffo payment method index */
  pay_method_index?: number
}

/**
 * Waffo Pancake payment request parameters
 */
export interface WaffoPancakePaymentRequest {
  /** Topup amount */
  amount: number
}

/**
 * Amount calculation request
 */
export interface AmountRequest {
  /** Topup amount to calculate */
  amount: number
}

/**
 * Affiliate quota transfer request
 */
export interface AffiliateTransferRequest {
  /** Quota amount to transfer */
  quota: number
}

/**
 * User wallet data
 */
export interface UserWalletData {
  /** User ID */
  id: number
  /** Username */
  username: string
  /** Current quota balance */
  quota: number
  /** Total used quota */
  used_quota: number
  /** Total request count */
  request_count: number
  /** Affiliate quota (pending rewards) */
  aff_quota: number
  /** Total affiliate quota earned (historical) */
  aff_history_quota: number
  /** Number of successful affiliate invites */
  aff_count: number
  /** User group */
  group: string
}

/**
 * Topup record status
 */
export type TopupStatus = 'success' | 'pending' | 'expired' | 'failed'

/**
 * Topup billing record
 */
export interface TopupRecord {
  order_type?: 'topup' | 'subscription'
  plan_id?: number
  plan_title?: string
  /** Record ID */
  id: number
  /** User ID */
  user_id: number
  /** Topup amount (quota) */
  amount: number
  /** Payment amount (actual money paid) */
  money: number
  /** Trade/order number */
  trade_no: string
  /** Payment method type */
  payment_method: string
  /** Creation timestamp */
  create_time: number
  /** Completion timestamp */
  complete_time?: number
  /** Payment status */
  status: TopupStatus
  /** Payment provider, such as epay or stripe */
  payment_provider?: string
  /** The stored order still waits for payment, even when shown as expired */
  awaiting_payment?: boolean
}

/**
 * Billing history response
 */
export interface BillingHistoryResponse {
  items: TopupRecord[]
  total: number
}

/**
 * Complete order request (admin only)
 */
export interface CompleteOrderRequest {
  trade_no: string
}
