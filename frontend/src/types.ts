export type ItemModification = {
  action: string
  detail: string
  source: string
  created_at: string
  user_name: string
}

export type DealType = 'sku_swap' | 'bogo' | 'trial' | 'seasonal' | 'fully_free'

// A household member's planned trip (GET /api/trips). The Trip Planner that made
// these is removed (owner decision); Store Mode replaces it.
export type ShoppingTrip = {
  id: number
  user_id: number
  user_name: string
  trip_date: string
  trip_time: string
  time_label: string
  is_mine: boolean
  created_at: string
}

export interface ReceiptSummary {
  id: number
  image_hash: string
  items_found: number
  items_matched: number
  store_name: string
  transaction_date: string
  total_cents: number
  status: string
  swaps_verified: number
  created_at: string
}

export interface ReceiptLineItem {
  id: number
  raw_text: string
  price_cents: number
  quantity: number
  matched_item_id?: number
  matched_name?: string
  confidence: 'low' | 'medium' | 'high' | 'rejected'
}
