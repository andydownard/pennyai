# Penny Swaps MVP — Technical Design Document

> **Status:** Draft v1 — March 2026
> **Author:** Product Team (PM, UX, Architect, Staff Dev)
> **Based on:** 3 focus group panels (18 participants total): 6 grocery shoppers, 6 CPG brand PMs, 6 receipt/fraud/compliance specialists
>
> Sections 1 to 11 are the March 2026 design. What the code does today, after the 2026-12-02 remediation, is in [section 12](#12-as-built-2026-12-02); where they differ, section 12 wins.

---

## 1. Executive Summary

Penny Swaps is the revenue engine for Thriftly. When a shopper's grocery list contains an item that matches an active brand campaign, Penny suggests an alternative product conversationally. The brand pays per accepted swap. Receipt verification closes the attribution loop.

**Four pillars of the swap lifecycle:**

```
┌─────────────┐    ┌──────────────┐    ┌───────────────┐    ┌──────────────┐
│  1. OFFER   │───▶│  2. VERIFY   │───▶│  3. CHARGE    │───▶│  4. REPORT   │
│  to shopper │    │  with receipt │    │  the brand    │    │  to brand PM │
└─────────────┘    └──────────────┘    └───────────────┘    └──────────────┘
  Inline swap        Photo/email        Per-acceptance       Dashboard +
  suggestion in      receipt scan       billing with         CSV export +
  shopping list      with OCR +         budget caps          competitive
                     item matching      and fraud            intel
                                        protection
```

---

## 2. System Architecture

```
                          PENNY SWAPS SYSTEM ARCHITECTURE
                          ================================

    ┌────────────────────────────────────────────────────────────────┐
    │                        SHOPPER APP                             │
    │  ┌──────────┐  ┌──────────┐  ┌───────────┐  ┌─────────────┐ │
    │  │ Shopping  │  │ Swap     │  │ Receipt   │  │ Savings     │ │
    │  │ List      │  │ Cards    │  │ Scanner   │  │ Dashboard   │ │
    │  └──────────┘  └──────────┘  └───────────┘  └─────────────┘ │
    └──────────────────────────┬─────────────────────────────────────┘
                               │
                    ┌──────────▼──────────┐
                    │   THRIFTLY API      │
                    │   (Go backend)      │
                    ├─────────────────────┤
                    │ /api/list           │ ← existing
                    │ /api/list/parse     │ ← existing (add swap matching)
                    │ /api/swaps/match    │ ← NEW: check for matching deals
                    │ /api/receipt        │ ← NEW: submit receipt image
                    │ /api/receipt/status │ ← NEW: check processing status
                    │ /api/savings        │ ← NEW: user savings summary
                    └──────────┬──────────┘
                               │
              ┌────────────────┼────────────────┐
              │                │                │
    ┌─────────▼────┐  ┌───────▼───────┐  ┌────▼──────────┐
    │   SQLite DB  │  │ Receipt Queue │  │ Image Storage │
    │  (existing)  │  │  (async)      │  │  (S3/Railway  │
    │  + new tables│  │               │  │   volume)     │
    └──────────────┘  └───────┬───────┘  └───────────────┘
                              │
                    ┌─────────▼─────────┐
                    │ PROCESSING PIPELINE│
                    │                    │
                    │ 1. Quality check   │
                    │ 2. Dedup (pHash)   │
                    │ 3. OCR extraction  │
                    │    (Textract)      │
                    │ 4. Entity resolve  │
                    │    (Claude)        │
                    │ 5. Item matching   │
                    │ 6. Fraud scoring   │
                    │ 7. Claim creation  │
                    └────────────────────┘

    ┌────────────────────────────────────────────────────────────────┐
    │                     BRAND PORTAL (Phase 2)                     │
    │  ┌──────────┐  ┌──────────┐  ┌───────────┐  ┌─────────────┐ │
    │  │ Campaign  │  │ Budget   │  │ Dashboard │  │ Competitive │ │
    │  │ Setup     │  │ Manager  │  │ & Reports │  │ Intel       │ │
    │  └──────────┘  └──────────┘  └───────────┘  └─────────────┘ │
    └────────────────────────────────────────────────────────────────┘
```

---

## 3. Pillar 1: Offer to Shopper

### 3.1 How Swap Matching Works

When a user's list is loaded or items are parsed, the backend checks for matching active campaigns:

```
User adds "Heinz Ketchup" to list
        │
        ▼
┌─────────────────────┐
│ Swap Matcher         │
│                      │
│ 1. Normalize item    │──▶ "heinz ketchup" → brand:"Heinz", category:"Ketchup"
│ 2. Find campaigns    │──▶ SELECT from brand_deals WHERE competitor matches
│ 3. Check eligibility │──▶ User not at frequency cap? Budget remaining?
│ 4. Check suppressions│──▶ User hasn't declined this swap 3x?
│ 5. Rank by relevance │──▶ User profile axis: price? ingredients? convenience?
│ 6. Return top match  │──▶ { deal, product, discount, why }
└─────────────────────┘
```

### 3.2 UX Requirements (from Shopper Focus Group)

| Requirement | Detail | Source |
|---|---|---|
| **Inline placement** | Swap card appears below the matched item in the list, not as notification or modal | 6/6 consensus |
| **Personalized "why"** | Lead with user's primary value axis: price for budget shoppers, ingredients for health-conscious | Marcus, Priya, Sarah |
| **Unit price normalization** | Always show price-per-oz or price-per-unit, not just raw savings | Linda, James, Devon |
| **3-strike rule** | After 3 declines of a specific swap, permanently suppress for that user | 6/6 unanimous |
| **Planning mode only** | No swap suggestions after user starts a shopping trip | James, Sarah, Linda |
| **Frequency cap** | Default 2-3 per session, user-configurable, unlimited mode available | Compromise position |
| **Pre-trip preview** | "Penny's Picks" — consolidated swap review before shopping begins | James (strong signal) |
| **Allergen hard filter** | Swap suggestions MUST NOT conflict with user's dietary restrictions | Priya (safety issue) |
| **Sponsored label** | Every paid swap carries a visible "Brand Partner" disclosure | Sarah, Marcus, Priya |
| **Consistent tone** | Penny's enthusiasm level identical for sponsored and organic suggestions | James, Devon |
| **Decline feedback** | User can optionally say WHY they declined (trains Penny) | Devon |

### 3.3 Swap Card Design

```
┌────────────────────────────────────────────────┐
│  [Logo]  Sir Kensington's Classic Ketchup      │
│          20oz · $4.49 ($0.22/oz)               │
│          Save $1.50 vs Heinz ($0.30/oz)        │
│                                    Brand Partner│
│  ┌──────────┐  ┌──────────┐  ┌────┐           │
│  │   Swap   │  │ No thanks│  │Why?│           │
│  └──────────┘  └──────────┘  └────┘           │
└────────────────────────────────────────────────┘
```

- "Swap" = primary action (filled button, brand color)
- "No thanks" = secondary (ghost button)
- "Why?" opens expandable panel with real data (ingredients comparison, ratings, etc.)
- "Brand Partner" = small text label, always visible on paid swaps

### 3.4 Database Tables

```sql
-- Active brand campaigns
CREATE TABLE brand_deals (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    brand_id            INTEGER NOT NULL REFERENCES brands(id),
    campaign_name       TEXT NOT NULL,
    competitor_brand    TEXT,               -- NULL = category-wide targeting
    competitor_product  TEXT,               -- specific product to match against
    offer_product       TEXT NOT NULL,      -- the product being suggested
    offer_product_id    INTEGER REFERENCES products(id),
    discount_cents      INTEGER NOT NULL,   -- savings for the shopper
    charge_cents        INTEGER NOT NULL,   -- what the brand pays per swap
    budget_total_cents  INTEGER NOT NULL,   -- total campaign budget
    budget_remaining    INTEGER NOT NULL,   -- decremented on each accepted swap
    daily_cap_cents     INTEGER,            -- optional daily budget cap
    daily_spent_cents   INTEGER DEFAULT 0,  -- reset at midnight UTC
    max_swaps_per_user  INTEGER DEFAULT 3,  -- per-campaign per-user limit
    cooldown_days       INTEGER DEFAULT 42, -- minimum days between repeat swaps for same user
    status              TEXT NOT NULL DEFAULT 'active',
        -- 'draft', 'active', 'paused', 'exhausted', 'completed', 'cancelled'
    copy_template       TEXT,               -- brand-approved Penny copy (optional)
    starts_at           DATETIME NOT NULL,
    ends_at             DATETIME NOT NULL,
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Every swap interaction
CREATE TABLE swap_events (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             INTEGER NOT NULL REFERENCES users(id),
    household_id        INTEGER REFERENCES households(id),
    deal_id             INTEGER NOT NULL REFERENCES brand_deals(id),
    list_item_id        INTEGER REFERENCES list_items(id),
    action              TEXT NOT NULL,
        -- 'offered', 'accepted', 'declined', 'dismissed', 'expired'
    decline_reason      TEXT,              -- user-provided: 'tried_before', 'dietary', 'brand_loyal', etc.
    original_item       TEXT NOT NULL,     -- what was on their list
    swap_item           TEXT NOT NULL,     -- what was suggested
    discount_cents      INTEGER NOT NULL,
    charge_cents        INTEGER NOT NULL,  -- what brand was charged (0 if not accepted)
    receipt_verified    INTEGER DEFAULT 0, -- set to 1 when receipt confirms purchase
    receipt_id          TEXT,              -- FK to receipts table
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Track suppressions (3-strike rule)
CREATE TABLE swap_suppressions (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             INTEGER NOT NULL REFERENCES users(id),
    deal_id             INTEGER NOT NULL REFERENCES brand_deals(id),
    decline_count       INTEGER NOT NULL DEFAULT 1,
    suppressed          INTEGER NOT NULL DEFAULT 0, -- 1 = permanently suppressed
    last_declined_at    DATETIME DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(user_id, deal_id)
);
```

### 3.5 API Endpoints

```
GET  /api/swaps/match
  Query: (uses session user + their current list)
  Response: [{ deal_id, offer_product, discount_cents, why_text, brand_logo_url, unit_price_comparison }]
  Notes: Called when list loads and after items are added. Returns max N matches
         based on user's frequency preference. Excludes suppressed deals.

POST /api/swaps/respond
  Body: { deal_id, action: "accepted"|"declined"|"dismissed", decline_reason? }
  Response: { success: true, savings_cents?, list_item_updated? }
  Notes: On accept: replaces item on list, decrements budget, logs swap_event.
         On decline: increments suppression counter. 3rd decline = permanent suppress.
```

---

## 4. Pillar 2: Verify with Receipt

### 4.1 Receipt Processing Pipeline

```
                    RECEIPT VERIFICATION PIPELINE
                    =============================

CAPTURE                          INGEST                     PROCESS
───────                          ──────                     ───────
[In-app guided   ]              [Upload API ]              [Quality check    ]
[  capture       ]──┐           [           ]              [  (blur/dark)    ]
[  (quality gate)]  │           [1. UUID     ]              │
                    ├──────────▶[2. Timestamp]──────────────▶[Perceptual hash ]
[Camera roll     ]  │           [3. SHA-256  ]              [  (dedup check) ]
[  upload        ]──┘           [4. Store S3 ]              │
                                [5. Audit log]              [Date check      ]
[Email receipt   ]──────────────[6. Return ID]              [  (EXIF vs print)]
[  forward       ]                                          │
                                                            ▼
EXTRACT                          MATCH                      DECIDE
───────                          ─────                      ──────
[AWS Textract    ]              [Lookup DB   ]             [confidence > 0.85]
[  Expense Model ]──────────────▶[  UPC match ]────────────▶[  AUTO VERIFY   ]
[                ]              [  Brand fuzzy]             │
[Returns:        ]              [  Abbrev DB  ]             [0.65 < c < 0.85 ]
[  store, date   ]              │                          [  USER CONFIRM   ]
[  line items    ]              [Claude LLM   ]             │
[  totals        ]              [  (long tail)]             [confidence < 0.65]
[  UPCs          ]              [  Flag as    ]             [  UNMATCHED      ]
                                [  llm_resolved]            │
                                                            ▼
                                                   [Match to campaigns ]
                                                   [Create swap_claim  ]
                                                   [30-day payout hold ]
                                                   [Emit analytics event]
```

### 4.2 Accuracy Targets

| Stage | Target | Minimum | Notes |
|---|---|---|---|
| Store name | 97% | 93% | Critical for store-specific campaigns |
| Transaction date | 99% | 97% | Critical for fraud prevention |
| Total amount | 99% | 97% | Critical for dispute resolution |
| Line items extracted | 90% | 85% | Acceptable to miss some; must not false-positive |
| Item-to-product match (lookup) | 85% | 80% | Deterministic, auditable |
| Item-to-product match (LLM fallback) | 75% | 65% | For unmatched long-tail |
| End-to-end auto-verify rate | 70%+ | 60% | Without user confirmation |
| Fraud false positive rate | <2% | <4% | Legitimate receipts wrongly flagged |

### 4.3 Receipt Database Tables

```sql
CREATE TABLE receipts (
    id                  TEXT PRIMARY KEY,            -- UUID
    user_id             INTEGER NOT NULL REFERENCES users(id),
    household_id        INTEGER REFERENCES households(id),
    submitted_at        DATETIME NOT NULL,           -- server timestamp
    capture_method      TEXT NOT NULL,               -- 'in_app_live', 'camera_roll', 'email_parsed'
    device_type         TEXT,
    image_storage_key   TEXT,                        -- S3/volume path
    image_sha256        TEXT NOT NULL,
    perceptual_hash     TEXT,                        -- for dedup
    raw_ocr_text        TEXT,
    store_name          TEXT,
    store_chain         TEXT,                        -- normalized: "Walmart"
    transaction_date    DATE,
    total_cents         INTEGER,
    math_valid          INTEGER,                     -- 1 = line items sum to total
    fraud_score         REAL,                        -- 0.0-1.0 composite
    processing_status   TEXT NOT NULL DEFAULT 'pending',
        -- 'pending', 'processing', 'complete', 'rejected_fraud', 'rejected_quality'
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE receipt_line_items (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    receipt_id          TEXT NOT NULL REFERENCES receipts(id),
    line_number         INTEGER,
    raw_text            TEXT NOT NULL,
    quantity            REAL,
    unit_price_cents    INTEGER,
    line_total_cents    INTEGER,
    upc_raw             TEXT,
    resolved_brand      TEXT,
    resolved_product    TEXT,
    resolution_method   TEXT,     -- 'upc', 'lookup', 'llm', 'user_confirmed', 'unmatched'
    resolution_confidence REAL,
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Receipt hash registry for dedup
CREATE TABLE receipt_hashes (
    perceptual_hash     TEXT PRIMARY KEY,
    first_receipt_id    TEXT NOT NULL,
    first_user_id       INTEGER NOT NULL,
    submitted_at        DATETIME NOT NULL,
    collision_count     INTEGER DEFAULT 0
);

-- Swap claims tied to receipt verification
CREATE TABLE swap_claims (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    swap_event_id       INTEGER NOT NULL REFERENCES swap_events(id),
    receipt_id          TEXT NOT NULL REFERENCES receipts(id),
    receipt_line_item_id INTEGER REFERENCES receipt_line_items(id),
    status              TEXT NOT NULL DEFAULT 'pending',
        -- 'pending', 'verified', 'rejected', 'paid_out', 'reversed'
    match_confidence    REAL,
    fraud_hold          INTEGER DEFAULT 0,
    verified_at         DATETIME,
    eligible_payout_at  DATETIME,           -- verified_at + 30 days
    paid_out_at         DATETIME,
    reward_cents        INTEGER,
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Immutable audit log for all claim transitions
CREATE TABLE claim_audit_log (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_id            INTEGER REFERENCES swap_claims(id),
    receipt_id          TEXT REFERENCES receipts(id),
    event_type          TEXT NOT NULL,
        -- 'submitted', 'extracted', 'matched', 'verified', 'rejected',
        -- 'fraud_flagged', 'payout_scheduled', 'paid_out', 'reversed', 'disputed'
    actor               TEXT NOT NULL,      -- 'system', 'user', 'admin'
    metadata            TEXT,               -- JSON details
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Retailer abbreviation dictionary (grows from user confirmations)
CREATE TABLE retailer_abbreviations (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    store_chain         TEXT,               -- NULL = cross-retailer
    raw_text            TEXT NOT NULL,       -- "SKEN KETCH 20OZ"
    resolved_brand      TEXT NOT NULL,       -- "Sir Kensington's"
    resolved_product    TEXT,                -- "Classic Ketchup"
    confidence          REAL DEFAULT 1.0,
    source              TEXT,                -- 'curated', 'user_confirmed', 'llm'
    confirmation_count  INTEGER DEFAULT 1,
    UNIQUE(store_chain, raw_text)
);
```

### 4.4 API Endpoints

```
POST /api/receipt
  Body: multipart form data with image file
  Response: { receipt_id, status: "processing" }
  Notes: Stores image, computes hash, checks dedup, queues for processing.
         Returns immediately — processing is async.

GET  /api/receipt/{id}/status
  Response: { status, items_found?, matches?, savings_cents? }
  Notes: Polled by frontend. When complete, shows what was found.

POST /api/receipt/{id}/confirm
  Body: { line_item_id, confirmed_product: "Sir Kensington's Ketchup" }
  Notes: User confirms a low-confidence match. Feeds back into abbreviation DB.
```

### 4.5 Evidence Retention Policy

| Tier | Duration | What | Where |
|---|---|---|---|
| Active | 0-24 months | Original image, OCR text, all audit logs | Primary storage (S3/volume) |
| Cold | 24-84 months | Same, compressed | Archival storage |
| **Total** | **7 years** | Full evidence chain | Per compliance requirements |

- **Right to delete:** Honored except for fraud-flagged accounts
- **Chain of custody:** SHA-256 hash computed at upload, stored in append-only audit log
- **Brand access:** NEVER see receipt images — only aggregated verification results
- **Thriftly = trusted intermediary** between shopper PII and brand reporting

### 4.6 Fraud Prevention (Priority Order)

**Tier 1 — Prevent (at upload, near-zero cost):**
1. Perceptual hash deduplication (block reused receipts)
2. Rate limiting: 3 receipts/day, 10/week per user
3. Date consistency: receipt date within promotion window, EXIF plausible
4. New account gate: accounts <24h old → manual review

**Tier 2 — Detect (async processing):**
5. Math validation: line items must sum to total
6. Error Level Analysis: detect image manipulation
7. Price plausibility: prices in expected range for product

**Tier 3 — Investigate (batch/flagged):**
8. Device fingerprint clustering (multi-account detection)
9. Cross-user receipt dedup (same receipt, different users)
10. Buy-return defense: 30-day payout hold on all claims

---

## 5. Pillar 3: Charge the Brand

### 5.1 Billing Model

| Parameter | Value | Source |
|---|---|---|
| **Billing trigger** | Per accepted swap only (NOT per offer/impression) | 6/6 brand PM consensus |
| **Standard rate** | $1.50 per accepted swap | Roadmap |
| **Founding Brand rate** | $1.00 per accepted swap, **18-month contractual lock** | Rachel's requirement |
| **Verified purchase premium** | +$1.00 per receipt-verified purchase (total $2.50) | Tom willing to pay |
| **Payment: small accounts** | Credit card, pre-funded deposit | Carlos |
| **Payment: enterprise** | Net-30 invoicing for accounts >$10K/month | Anika (non-negotiable) |

### 5.2 Budget Controls

```
Campaign Budget Architecture:

                    ┌──────────────────────┐
                    │   TOTAL CAMPAIGN     │
                    │   BUDGET ($10,000)   │
                    └──────────┬───────────┘
                               │
                    ┌──────────▼───────────┐
                    │   DAILY CAP ($500)   │ ← Hard stop, not soft limit
                    │   Reset: midnight UTC│
                    └──────────┬───────────┘
                               │
                    ┌──────────▼───────────┐
                    │   WEEKLY CAP ($2000) │ ← Optional
                    │   Reset: Monday UTC  │
                    └──────────────────────┘

On ANY cap hit:
  1. Campaign pauses IMMEDIATELY (mid-request if necessary)
  2. Email alert sent to brand PM within 5 minutes
  3. Campaign resumes ONLY on explicit brand action (no auto-resume)
  4. "Cap hit" event logged in campaign audit trail
```

### 5.3 Billing Edge Cases

| Scenario | Behavior | Rationale |
|---|---|---|
| Swap accepted but receipt shows competitor bought | Brand NOT charged for verified tier | Rachel's requirement — charge only on verified purchase |
| Budget exhausted mid-day | Campaign pauses, no degraded UX (no "offer expired" cards) | Megan's requirement |
| User accepts swap then returns product | 30-day hold covers typical return windows | Anthony's recommendation |
| Fraud detected after billing | Credit issued within one billing cycle | Carlos's requirement |
| Dispute on swap count | Self-service reconciliation tool: brand sees row-level log | Carlos, Tom |

### 5.4 Database Tables

```sql
-- Brand billing accounts
CREATE TABLE brand_accounts (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             INTEGER NOT NULL REFERENCES users(id), -- brand PM's user account
    company_name        TEXT NOT NULL,
    billing_type        TEXT NOT NULL DEFAULT 'prepaid',  -- 'prepaid', 'invoiced'
    balance_cents       INTEGER DEFAULT 0,               -- prepaid balance
    stripe_customer_id  TEXT,
    founding_brand      INTEGER DEFAULT 0,               -- 1 = $1.00 rate, locked 18 months
    founding_rate_expires DATETIME,
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Transaction ledger (append-only)
CREATE TABLE brand_transactions (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    brand_account_id    INTEGER NOT NULL REFERENCES brand_accounts(id),
    type                TEXT NOT NULL,
        -- 'deposit', 'swap_charge', 'verified_charge', 'refund', 'credit', 'payout'
    amount_cents        INTEGER NOT NULL,  -- positive = credit, negative = charge
    deal_id             INTEGER REFERENCES brand_deals(id),
    swap_event_id       INTEGER REFERENCES swap_events(id),
    description         TEXT,
    created_at          DATETIME DEFAULT CURRENT_TIMESTAMP
);
```

---

## 6. Pillar 4: Report to Brand PM

### 6.1 Dashboard Metrics (Priority Order)

**MVP Dashboard (required at launch):**

| # | Metric | Definition | Refresh |
|---|---|---|---|
| 1 | Total spend | Cumulative charges, current campaign | Real-time |
| 2 | Swaps accepted | Count of accepted swaps | Daily |
| 3 | Acceptance rate | Accepted / offered | Daily |
| 4 | Cost per swap | Total spend / accepted swaps | Daily |
| 5 | Budget remaining | Total + daily caps + burn rate | Real-time |
| 6 | Verified purchases | Receipt-confirmed count (when available) | Daily |
| 7 | Cost per verified purchase | Spend / verified count | Daily |
| 8 | Fraud rate | Platform-published aggregate fraud flag % | Weekly |

**Phase 2 Dashboard (enterprise retention):**

| # | Metric | Definition | Why |
|---|---|---|---|
| 1 | First-time trial rate | % of converters with no prior purchase history | "Biggest budget-increase trigger" — Rachel |
| 2 | 30-day repeat rate | % of converters buying again within 30 days | "If 35% repeat, I triple budget" — Anika |
| 3 | Geographic breakdown | Acceptance rate by state/metro | Required for regional brands |
| 4 | Competitive Swap Intel | Products swapped OUT of brand, anonymized, min threshold | "Killer feature" — Tom; FOMO engine |
| 5 | SKU-level breakdown | All metrics per individual product SKU | Tom multi-SKU requirement |

### 6.2 Export & Integration

| Format | Content | When |
|---|---|---|
| **CSV** | Row-level transaction log (non-negotiable for all brands) | On-demand + daily auto |
| **PDF** | Campaign summary for exec presentations | On-demand |
| **API** | REST endpoint: metrics by campaign_id + date range | Phase 2 (for Tableau/BI) |

### 6.3 Competitive Swap Intel (The FOMO Engine)

> "If I saw Heinz ketchup getting swapped for Sir Kensington's 50 times last week, I'd sign up today." — Kraft Heinz PM

Shows anonymized, aggregated data to ALL brands in a category:
- "In [Ketchup] category, [Brand X] was swapped out N times this week"
- "Top replacements: [Brand A] (23), [Brand B] (14), Other (10)"
- **Minimum threshold:** Don't show data for <10 events (prevents inference attacks)
- Visible even to brands without active campaigns (drives sign-ups)

### 6.4 Dispute Resolution

| Step | SLA | Action |
|---|---|---|
| Brand reports discrepancy | — | Self-service: compare dashboard count to CSV export |
| If discrepancy confirmed | 24h initial response | Thriftly support investigates |
| Resolution | 5 business days | Credit issued if Thriftly error confirmed |
| Fraud credits | Within 1 billing cycle | Retroactive refund for confirmed fraud |

---

## 7. Shopper Savings Experience

### 7.1 Savings Dashboard (PennyWallet)

```
┌────────────────────────────────────────┐
│  🎉  You've saved $14.50 this month!  │
│                                        │
│  This trip ········· $3.20             │
│  This month ········ $14.50            │
│  All time ·········· $47.80            │
│                                        │
│  ┌──────────────────────────────────┐  │
│  │  $5.50 more to reach $20! 🎯    │  │
│  │  ████████████████░░░░░░ 73%     │  │
│  └──────────────────────────────────┘  │
│                                        │
│  Recent savings:                       │
│  ✓ Sir Kensington's Ketchup  -$1.50   │
│  ✓ Banza Rotini             -$1.00    │
│  ○ Magic Spoon Cereal       -$0.70    │
│    ↳ Pending receipt verification      │
└────────────────────────────────────────┘
```

**Key UX Rules (from shopper focus group):**
- Show per-trip, monthly, AND all-time savings (three views)
- Goals motivate: "$5.50 away from $20 saved this month!"
- NEVER show declined swaps as "missed savings" — this is condescending
- Distinguish realized savings from pending (receipt verification)
- Referral earnings shown separately: "Swap savings: $4.50 | Guild earnings: $12.30"
- Savings must be redeemable via a clear, short path (no trapped wallet)

---

## 8. Anti-Patterns (Things We Must NEVER Do)

These emerged across all three focus groups as trust-destroying behaviors:

| # | Anti-Pattern | Why It's Fatal | Mitigation |
|---|---|---|---|
| 1 | **Bait-and-switch pricing** | Savings figure wrong at user's actual store → trust collapse | Store-specific price verification required before surfacing swap |
| 2 | **Hidden sponsorship** | User discovers paid placements weren't disclosed → app deletion | "Brand Partner" label on every paid swap, always |
| 3 | **Relentless re-suggestion** | Same swap after explicit decline → "Penny isn't listening" | 3-strike permanent suppression, unanimous requirement |
| 4 | **Mid-trip interruption** | Swap suggestions during active shopping → friction in execution mode | Planning mode / shopping mode state boundary |
| 5 | **Empty "Why?"** | Marketing copy behind "Why?" button → confirms "just an ad" hypothesis | Real data: ingredient comparison, unit price, ratings |
| 6 | **Allergen-blind suggestions** | Swap conflicts with dietary restriction → safety incident | Hard pre-filter on allergen/dietary data, not soft warning |
| 7 | **Trapped wallet** | Earnings accumulate but can't be redeemed → resentment | Clear redemption path disclosed upfront |
| 8 | **Missed savings shaming** | "You could have saved $14.50" on declined swaps → condescending | Never frame deliberate choices as failures |
| 9 | **Excited Penny for paid products** | Detectable enthusiasm increase for sponsored items → fake feeling | Same tone whether sponsored or organic, enforce in prompt |
| 10 | **Silent swap card failures** | Cards fail to load in dead zones → broken experience | Pre-load swap data before trip or fail gracefully |
| 11 | **Charging per offer** | Per-impression dressed as performance → brands leave immediately | Per-acceptance only, non-negotiable |
| 12 | **Soft budget limits** | Budget "exceeded" → brand trust destroyed | Hard stops with immediate email alert |
| 13 | **Opaque fraud metrics** | Hidden fraud rate → brands assume the worst | Publish fraud rate in dashboard |

---

## 9. MVP Scope vs Phase 2

### MVP (Weeks 1-3)

| Component | Scope |
|---|---|
| **Swap matching** | Check list items against `brand_deals`, return matches, respect suppressions |
| **Swap UX** | Inline card below item, "Swap" / "No thanks", "Why?" with real data |
| **Swap events** | Log all offers, accepts, declines; decrement budget |
| **Admin seeding** | Andy manually creates first 10 deals via admin endpoint |
| **Receipt capture** | In-app guided photo + camera roll upload |
| **Receipt processing** | Textract extraction → Claude entity resolution → item matching |
| **Dedup** | Perceptual hash on upload |
| **Fraud basics** | Rate limiting, date check, math validation, 30-day payout hold |
| **Savings display** | Penny tells user their savings in chat |
| **Brand billing** | Pre-funded deposit, per-accepted-swap charge |
| **Brand reporting** | Simple dashboard: spend, swaps, acceptance rate, budget remaining |
| **CSV export** | Row-level transaction log |
| **Evidence** | Original image stored with SHA-256 hash, 2-year retention |
| **Audit log** | Append-only `claim_audit_log` for all state transitions |

### Phase 2 (Weeks 4-8)

| Component | Scope |
|---|---|
| **Brand Portal** | Self-serve campaign creation at brands.thrift.ly |
| **Stripe integration** | Card-on-file, pre-funded deposits, eventual invoicing |
| **Conversational swaps** | Penny explains WHY, answers follow-up questions about products |
| **Email receipts** | Parse forwarded email receipts from Instacart/Walmart/Target |
| **Advanced fraud** | ELA, font classifier, device fingerprinting, account clustering |
| **Retention metrics** | 30-day repeat rate, first-time trial rate |
| **Competitive Intel** | Category swap-out data with min threshold |
| **Reporting API** | REST endpoints for BI tool integration |
| **Invoicing** | Net-30 for enterprise accounts |
| **Copy approval** | Brand reviews Penny's swap suggestion language before campaign goes live |
| **PennyWallet** | Savings balance with real payout path |
| **Holdout testing** | Incrementality measurement for brands |

---

## 10. Key Decisions Log

| Decision | Choice | Alternatives Considered | Rationale |
|---|---|---|---|
| OCR provider | AWS Textract Expense Model | Google Document AI, Claude Vision only | Textract has purpose-built receipt model; Claude for reasoning layer on top |
| Billing trigger | Per accepted swap | Per offer, per verified purchase | Brand consensus unanimous; verified = premium tier |
| Receipt storage | Original image + SHA-256 | Compressed only, extracted text only | Chain of custody requires unmodified original |
| Matching primary | Deterministic lookup DB | LLM-only, hybrid only | Auditable, fast, consistent; LLM = fallback for long tail |
| Payout hold | 30 days | 7 days, 14 days, 60 days | Covers typical return window without excessive delay |
| Brand receipt access | Never (Thriftly = intermediary) | Aggregated access, on-demand image | PII protection + competitive moat as trusted intermediary |
| Exclusivity | No forced exclusivity | Category lockout option | Structurally favors incumbents, hurts challenger brands |
| Auction mechanism | Documented, transparent rules | Opaque algorithmic, highest bidder | All brand PMs demanded transparency |
| Frequency cap default | 2-3 per session | Unlimited, 1 per session | Compromise: curated default, power-user unlimited mode |
| Suppression rule | 3 declines = permanent | 5 declines, time-based reset | 6/6 shopper consensus on permanent after 3 |

---

## 11. Focus Group Participant Insights Worth Revisiting

### From Shoppers

- **Devon's "Swap Everything" mode:** Bulk-swap entire list to cheapest alternatives, review once. Power-user feature for brand-agnostic price-hunters. Consider for Phase 2.
- **Priya's paid ad-free tier:** Willing to pay subscription for no sponsored suggestions. Revenue diversification signal. Consider for Phase 3.
- **Marcus's two-tier badges:** "Independently Recommended" vs "Sponsored" as distinct trust tiers. Compelling but requires editorial judgment on which non-paid suggestions earn the badge.
- **James's pre-trip swap preview:** Consolidated "Penny's Picks" review before shopping. Aligns decisions with planning psychology. Build in MVP.

### From Brand PMs

- **Dave's category creation insight:** Penny Swaps positioned as digitally-native trade promotion = $15B market, not "shopper marketing app." Frame accordingly in investor materials and brand sales.
- **Anika's incrementality via holdout testing:** Standard in pharma/academic marketing, rare in shopper marketing. Single highest-leverage feature for unlocking enterprise budgets. Phase 2 priority.
- **Megan's copy approval:** Premium brands need creative control. Simple workflow, huge unlock. Phase 2.
- **Tom's verified purchase premium:** Brands will pay $2.50 per verified vs $1.50 per accepted. Two-tier pricing doubles revenue per verified swap.

### From Receipt Specialists

- **Two-stage pipeline consensus:** Dedicated OCR (Textract) + LLM reasoning (Claude) = better than either alone.
- **User confirmation flywheel:** Confirmations feed abbreviation DB → matching improves → fewer confirmations needed → better UX. Build the feedback loop in MVP.
- **30-day payout delay as MVP fraud defense:** Simple, effective, no engineering complexity. Buys time to build more sophisticated fraud detection.
- **Thriftly as trusted intermediary:** The privacy boundary (brands never see receipt images) is a competitive moat, not just compliance. Emphasize in brand sales.

---

## 12. As built (2026-12-02, updated 2026-12-05)

What the code does after the 2026-12-02 remediation. The endpoints differ from section 3.5 and 4.4: swaps are accepted through `POST /api/list/parse` with the text `accept_swap`, and offers are listed by `GET /api/list/swaps`.

### 12.1 Offers and accepts

- **Offer listing.** `GET /api/list/swaps` lists only offers whose deal is `status = 'active'`, has started (`starts_at <= now`, or `starts_at` is NULL), has not ended (`ends_at` null or `>= now`) and is under budget (`total_budget_cents = 0`, or `budget_spent_cents + budget_reserved_cents < total_budget_cents`; reserved money joined the sum with Y3, 2026-12-05). The offer generator in `handlers_swap.go` is stricter: it counts reserved money as unavailable, and offers a fully_free deal only when the budget has room for one more reservation (`max_rebate_cents + platform_fee_cents`), so a tap never meets "Deal budget exhausted". The two predicates differ (BACKLOG.md). Expired or exhausted deals keep `status = 'active'` in the database; nothing sweeps them, and they are filtered at read time.
- **Accept needs a live offer.** `accept_swap` answers 400 "Deal no longer available" unless all of these hold: `swap_item_id > 0`; the item is on the caller's household list; the deal is active and inside its `starts_at`/`ends_at` window; and an `offered` `swap_events` row exists for this user, deal and item with no later `declined` row. An offer whose list item was deleted or re-created can no longer be accepted. The JSON shape is unchanged.
- **Gates inside the transaction.** The accept re-checks, inside its transaction, the fully_free fraud gates (72-hour account age, which fails closed when `created_at` cannot be read; a Clerk identity when `require_verified_identity = 1`; one accept per household per deal, serialised by the advisory lock `swap_ff:h:<household>:<deal>` or `swap_ff:u:<user>:<deal>`) and the allergen hard filter. An ineligible accept answers 400 "Deal no longer available".
- **Allergen hard filter.** Matches singular forms and a fixed synonym map (`allergenSynonyms`, `handlers_swap.go`), ignores blank allergens, and blocks any deal with blank `allergen_notes` for a household that has declared an allergen (REB-11 default; open decision for Andy).
- **Decline** (`decline_swap`) is unchanged: it still stores a client-supplied item and deal id with no offer check (REB-D7).

### 12.2 Receipt confirmation

- `POST /api/receipts/{id}/confirm` accepts the request field `matched_name` and ignores it. Confirming can only promote the server's own match (confidence low or medium to high), and only once; a replay answers `confirmed: 0`. Only server values feed `retailer_abbreviations`. 30 requests per user per hour (429 over that).
- **One proof, one swap** (REB-6, W1, 2026-12-05). One line proves one swap. Each claim records its line in `swap_claims.line_item_id` and is inserted with `ON CONFLICT DO NOTHING`, so the unique indexes (12.5) pick the winner of a race or replay. `receipts.swaps_verified` is recounted from storage. Since PR 160, matching is described in 12.9 and replaces the old substring match on brand or product.
- **One receipt per image.** A scan claims its `receipts` row before checking anything off. When the same image races in twice, or a housemate sends the same image, the loser gets 200 with action `receipt_duplicate` ("Looks like I've already processed this receipt!") plus the stored `receipt_id`, `trip_id` and `swaps_verified`, checks nothing off, starts no verification and spends no scan slot (12.9).
- **Rejecting a line** withdraws a claim on it that is not settled yet (status `rejected`). A line whose claim has already settled cannot be rejected; the request is ignored for that line.
- **Check-off matches the labels sent** (PR 166, 2026-12-13). The model answers with the shopping-list labels it was shown (`receiptPromptEntries`: cleaned name, cut to 100 runes, `#<item id>` added when two collide). Only those labels match, each names one item, and an item is checked off at most once per scan.

### 12.3 fully_free verification

- **Who verifies** (Y14, PANEL-C, 2026-12-05). `verifyFullyFreeRebate` does the work for both callers: `POST /api/receipt/verify`, and the receipt scan and confirm job (`verifySwapPurchases`), which verifies the caller's own pending fully_free rebate for each swap event it has just claimed. The shopper triggers nothing beyond the scan, and nothing is sent to anyone. Verifying moves no money: a verified rebate is payable only through the admin payout queue after the 30-day hold (12.4).
- `POST /api/receipt/verify` needs the rebate's proven line (`provenLineForAcceptance`, 12.9): the `verified` claim for the rebate's swap event, owned by the caller, written by the verified-line path, whose own line has `price_cents > 0` and is not rejected. Without one it answers 409 `{error: "Scan your receipt first"}` and writes nothing; the rate-limit slot stays consumed. A claim written before PR 160 (`line_proof = 0`) verifies as before: priced from the cheapest confident line on the caller's receipt whose server match names the offer product or brand (`preProofReceiptPrice`; owner decision 2026-12-14).
- The rebate amount is the proven line's price, capped at `max_rebate_cents`. No other line on the receipt is read. `receipt_price_cents` and `receipt_image` are accepted and ignored; `swap_rebates.receipt_image_url` is written as `''`. Response keys are unchanged.
- No client calls this endpoint yet (REB-D1); since Y14 a receipt scan verifies the rebate instead. `GET /api/rebates/pending` lists the caller's fully_free rebates.

### 12.4 Payouts

- **Payable rule.** A `pending` swap rebate is payable only when a `verified` `swap_claims` row for the same `swap_event_id` and `user_id` has `payout_held_until <= NOW()`. A `verified` fully_free rebate is payable once `verified_at` is at least 30 days old (`rebateHoldDays`, `handlers_admin.go`). Owner decision 2026-12-14: claims made before receipt proof shipped (PR 160, `line_proof = 0`) pay and settle as before; nothing sets them aside or reads their receipts again. A `verified` row with a NULL `verified_at`, and any `pending_purchase` row, is never payable. Nothing changes at accept time: the rebate row, `swap_credits_cents` and the "saved" message stay as before.
- `GET /api/admin/payouts` lists payable rebates per user; each entry gains `rebate_ids` (ascending).
- `POST /api/admin/payouts` takes optional `rebate_ids` (int array, at most 500, distinct, positive) and `expected_total_cents`. With `rebate_ids` it issues exactly those rows in one transaction, or answers 409 `{error: "Payout list changed. Reload and try again."}` when any id is missing, belongs to another user, is not payable, or the sum differs from `expected_total_cents`. The response gains `total_cents`. The legacy `{user_id}` body still issues every payable rebate of that user. 60 POSTs per admin per 10 minutes. Admin "Mark Paid" sends `{user_id, rebate_ids, expected_total_cents}`. Issuing moves no money and writes no ledger row; payment is still a manual step.
- `GET /api/admin/dashboard` adds `rebates_verified_cents`, `rebates_pending_purchase_cents` and, since Y3, `fully_free_reserved_cents` (the sum of every deal's `budget_reserved_cents`); `rebates_pending_cents` and `rebates_issued_cents` are unchanged (the pending figure still includes unproven rows).
- `GET /api/earnings`: `original_item_name` is empty unless the swapped item belongs to someone in the caller's household. Since Y6, 'duplicate' rows are left out of earnings, `GET /api/rebates`, `GET /api/rebates/pending`, `GET /api/receipts/claims`, wrapped, milestones and cohort savings. Since Y14, an 'ended' rebate is listed by earnings and `GET /api/rebates` but counts toward no total, and is left out of wrapped, milestones and cohort savings.

### 12.5 Schema added

- `swap_rebates.issued_at` (TIMESTAMPTZ) and `swap_rebates.issued_by` (TEXT NOT NULL DEFAULT '', the admin's `users.id`), set when a rebate is marked issued.
- `brand_deals.demo_retired_at` (TIMESTAMPTZ, nullable). See [DEPLOYMENT.md](./DEPLOYMENT.md), "Demo swap deals".
- REB-6 (W1, 2026-12-05): `swap_claims.line_item_id` (INTEGER, nullable; legacy claims have none) and four unique indexes: `idx_swap_claims_one_verified` (one verified claim per `swap_event_id`), `idx_swap_claims_one_per_line` (one verified claim per `line_item_id`), `idx_receipts_user_hash_uniq` (one receipt per `user_id` and `image_hash`) and `idx_swap_rebates_one_per_event` (one rebate per `swap_event_id` whose status is not `duplicate`).
- Before each index is built, a boot step neutralises rows that would break it; no row is deleted. Extra verified claims and extra unsettled rebates (`pending`, `pending_purchase`) get the new status `duplicate`; a settled rebate (`verified`, `issued`, `paid`) is never touched. A duplicate receipt gets `:dup:<id>` appended to its `image_hash`. User-facing sums and lists exclude `duplicate` rows since Y6 (12.4).
- REB-10 (Y3, 2026-12-05): `brand_deals.budget_reserved_cents` (INTEGER NOT NULL DEFAULT 0); `swap_rebates.reserved_cents` (INTEGER NOT NULL DEFAULT 0), `reserved_until` and `reservation_released_at` (TIMESTAMPTZ, nullable); the partial index `idx_swap_rebates_reserved` on `swap_rebates(reserved_until) WHERE reserved_cents > 0`. No backfill: rebates accepted before Y3 hold no reservation.
- Y14: `swap_rebates.status` may be `ended` (no schema change). `BrandDeal` JSON gains `budget_reserved_cents`; `GET /brand/dashboard` gains `total_reserved_cents`; the parse response gains an optional `penny_line`.

### 12.6 Brand deal create and edit (L12, 2026-12-04)

- Create and edit validate money against the category tier minimum, a $100.00 discount cap and a $1,000,000.00 budget cap, and require a budget of at least the discount (no unlimited budgets). An edit validates the new values merged over the stored ones, and the UPDATE re-checks budget against discount so two concurrent edits cannot break it.
- A fully_free deal's platform fee is at least $1.00. Its `max_rebate_cents` is capped at $100.00 even when the brand also sends a discount (B-R5, W5, 2026-12-05). The budget must be at least the rebate plus the fee (after the $1.00 minimum), on create and on any `PUT` that changes the budget; the `PUT` also checks it in the UPDATE's WHERE clause. A `PUT` cannot change the rebate or the fee. The refusal is 400 "Budget must be at least $X: one $Y rebate plus the $Z platform fee." (panel GO, Small, 2026-12-05). The admin deal edit has no such rule (BACKLOG.md).
- **Budget floor** (owner decision 9, Y14, PANEL-C, 2026-12-05). The brand and admin deal `PUT`s never cut a budget below what the deal has committed: `budget_spent_cents + budget_reserved_cents`. The test sits in the UPDATE's WHERE clause (`budgetFloorSQL`). An unlimited budget (0), an unchanged budget and a raise always pass, so the rule forbids only a cut, and a legacy row already below the floor can still be edited or paused; going from unlimited to a finite budget is a cut. The refusal is 400 "Budget must be at least $X: $Y already spent plus $Z held for swaps awaiting a receipt." The brand reply names the highest floor the new budget fails (the discount, one fully_free rebate plus the fee, or the committed sum). A refused admin `PUT` re-reads the amounts and tries again, at most three times in all, in case they moved. The admin page and the brand portal show the server's refusal text.
- The only status changes a brand may make are pause (from active) and resume (from paused, with an approved review). Resume also works on a deal an admin paused (BACKLOG.md). A deleted or rejected deal cannot be edited.
- A real change to the discount, `why_bullets` or `allergen_notes` on an approved, active or paused deal sends it back to review in the same UPDATE. The rules and status codes are in [SECURITY.md](./SECURITY.md), Brand Portal Accounts.

### 12.7 Not yet decided

How brands are charged for accepted swaps (REB-13, BRN-12), what counts as proof of purchase (REB-5), and the payout rule for swaps that are not fully_free (REB-9) are open decisions for Andy, listed in [INBOX.md](./INBOX.md). Two questions from the 2026-12-05 batch are in BACKLOG.md: what to do with fully_free rebates left pending, and whether a receipt must postdate the swap accept.

### 12.8 fully_free reservations and late receipts (REB-10, G32; owner decisions 4, 7, 8 and 9, 2026-12-05)

- **Accept reserves** (Y3). A fully_free accept holds `max_rebate_cents + platform_fee_cents` of the deal's budget for 24 hours (`fullyFreeReservationTTL`), in the accept transaction, with a conditional UPDATE: `budget_spent_cents + budget_reserved_cents` never passes `total_budget_cents`. The rebate row records the hold in `reserved_cents` and its end in `reserved_until` (database clock). Without room, accept answers 400 "Deal budget exhausted" and writes nothing. Invariant: a deal's `budget_reserved_cents` equals the sum of its rebates' `reserved_cents`; both change in one transaction, and a hold is cleared only while its rebate row is locked (rebate row first, then the deal).
- **Accept line** (Y14). Penny says "Nice swap! Snap your receipt within 24 hours to get your rebate." The server sends it as `message` and as `penny_line`; it replaced "It's FREE! Add … to your cart — scan your receipt after purchase to get $X back."
- **Verify consumes the hold.** A live hold that covers the rebate plus the fee pays even if the budget was cut meanwhile. Without a live hold (it lapsed, or the rebate predates Y3) or when the cost exceeds the hold, the debit needs free budget: spent, plus the debit, plus every other live hold, within the budget (decision 7).
- **Sweep.** At boot, every 5 minutes, and for one deal before each accept on it, `releaseExpiredFullyFreeReservations` releases each hold that has lapsed or whose rebate is no longer `pending_purchase`, each in its own transaction, exactly once. The rebate stays `pending_purchase` without a hold.
- **Late and refused: 'ended'** (decision 8, Y14). When the debit is refused and the rebate has no live hold, the rebate becomes `ended`, a terminal status, in the same transaction, and any stale hold is released. A refusal while its own hold is live leaves the rebate as it was. `POST /api/receipt/verify` answers both with the unchanged 400 "Deal budget exhausted — rebate cannot be verified". Earnings shows the ended row (DESIGN_SPEC.md); nothing is sent.
- **Who sees it.** `BrandDeal.budget_reserved_cents`, `total_reserved_cents` on the brand dashboard, `fully_free_reserved_cents` on the admin dashboard. The brand portal's "remaining" does not yet subtract reserved money (BACKLOG.md).
- Tests: `reb10_fully_free_reservation_test.go`, and `TestG32_FullyFreeConcurrentAcceptsReserveBudgetAndVerifyPays` (two accepts race for a budget that covers one rebate).

### 12.9 Receipt proof on durable trips (PR 160, 2026-12-13)

FIX_LIST rows 8, 31 and 37, build requirement 5, release review items 1 and 6. Code: `receipt_trips.go`, `handlers_receipt.go`.

- **Trips.** A trip (`trips`, `trip_swaps`) records the store, the household, and for each accepted swap the rebate owner, product, pack size, accept time and deadline (the brand hold's expiry, which is the window the shopper was told: 24 hours for fully_free, `receipt_grace_days` otherwise; `acceptanceDeadlineSQL`). A clear (`POST /api/list/clear`, the saved-list overwrite) saves the acceptances on the items it deletes, in the same transaction; a clear that deletes nothing saves no trip. "Done shopping" and every receipt scan save the acceptances on items still on the list, else use the household's latest trip, else an empty one, so every new receipt names a trip. A scan uses the `trip_id` the app sent unless a newer trip exists, then the newer one. `trip_swaps.swap_event_id` is unique: an acceptance is in one trip.
- **Who may use a trip.** A household trip only while the caller is in that household now; a personal trip only by its creator while it is personal. Another trip answers 404 before the model runs. A trip's acceptance is claimable only while its rebate owner is the scanner or still in the trip's household. The claim is written for the rebate owner.
- **Matching** (`matchSwapLine`). Proof is the printed line only (`raw_text`). Proven on its own: brand printed, product printed in full, the deal's pack size printed with the same quantity and unit ("18OZ" never proves 8 oz), the purchase on or after the acceptance in the shopper's local date (their UTC offset is recorded at accept) and, when the receipt prints a time, not before the minute of acceptance, up to the day after the deadline (owner decision 2026-12-14, no earlier-day slack), and a price. A contradiction proves nothing and nothing overrides it: unpriced line, neither brand nor product on the line, another pack size, a date out of window, another store. Uncertain lines go to the shopper's check-item review (`review_swap_event_id`, label written to `matched_name`): brand only with the product not printed, brand not printed, product abbreviated, size not printed. A receipt with no canonical date (`canonicalReceiptDate`, YYYY-MM-DD) or no total proves nothing and asks nothing. The shopper's explicit yes (`shopper_confirmed`) verifies an uncertain line; owner decision 2026-12-13: this includes a brand-only line on a fully_free deal. A server match from a list name or the abbreviation database (`matched_name`) counts only after the shopper confirms it. Most specific product first; one line per claim.
- **Store.** A trip records the household's Store Mode store when chosen in the last day, and pins it only on the acceptances whose item was checked off (`trip_swaps.store_name`); an acceptance not bought yet carries no store and may be bought anywhere. The matcher checks the receipt's store against that pin.
- **Settlement.** Claims are written by the ledger (`recordVerifiedClaim`, PR 161) for the rebate owner, with `line_proof = 1`, and settled by `onSwapPurchaseProven` in the same job; the ledger sweep (`retryProvenSettlements`) retries any settlement a failure interrupted. A `line_proof` claim is priced and settled from its own line (`ProvenLine`, rechecked against the line at settlement). A claim written before PR 160 keeps its status and pays and settles as before (owner decision 2026-12-14): its on-time receipt protects the hold, the retry sweep settles it, and its fully_free rebate is priced by the old rule (`hasPreProofClaim`, `preProofReceiptPrice`).
- **Proven line.** `ProvenLine` / `provenLineForAcceptance` is the result the money ledger settles from: claim, receipt, line, rebate owner, price.
- **One upload per image**: per user (`idx_receipts_user_hash_uniq`), per household (`receipts.household_id`, `idx_receipts_household_hash_uniq`) and per trip (`idx_receipts_trip_hash_uniq`).
- **List photos** (row 31). `photo_captures` holds one claim per user and photo plus text per 24 hours, taken before the model runs. A replay answers 200 `photo_duplicate` and adds nothing; a failed parse releases the claim.
- **Receipt upload** (row 37). The app resizes receipt photos with the list-photo resize, at 1568 px on the long side (list photos stay 1024 px), and sends the `trip_id` it got from the last clear or "done shopping".
- Schema (additive): tables `trips`, `trip_swaps`, `photo_captures`; columns `receipts.trip_id`, `receipts.household_id`, `swap_claims.line_proof`, `receipt_line_items.review_swap_event_id`, `receipt_line_items.shopper_confirmed`, `trip_swaps.required_quantity`, `swap_events.household_id`, `receipt_line_items.unit_of_claim_id`, `receipts.transaction_time`, `swap_events.utc_offset_minutes`, `trip_swaps.store_name`; one-time data steps `pr160_acceptance_households` and `pr160_orphan_acceptance_trips` (`data_migrations`).
- **Post-merge hardening** (PR 160 re-review). Receipts are deduplicated by a hash of the decoded image bytes (`receiptImageHash`), so a data URL and raw base64 of one photo are one upload. The ledger's expiry protection (`holdProtectedSQL`, the fully_free live-hold check) counts a pending upload or a verified receipt from a housemate when the acceptance is on their shared trip. Rejecting a line, writing a claim (`recordVerifiedClaim`) and settling (`settleSwapInTx`, `verifyFullyFreeRebate`) all lock the line row and recheck it (`lockProvenLine`), so a rejected line never pays. `recordVerifiedClaim` locks the scanner and owner rows and rechecks trip and household membership (`lockClaimParties`). The retry sweep and settlement also finish claims made before PR 160, as before. A deal with no grace days gets seven for both the hold and the trip deadline (`receiptGraceWindow`, `receiptGraceDaysSQL`).
- **Fable re-check** (PR 160). One purchase pays one claim per household: a claim is refused when another receipt of the same purchase (date, total and offer; see the final review below) already holds a verified claim, and that receipt was scanned by the same shopper, in the same household, or in the household of the trip holding the acceptance (`samePurchaseClaimedSQL`), so a retaken photo never pays twice, even after a housemate leaves. Claims on one purchase take turns (`lockPurchaseClaims`, an advisory lock), so two photos proven at once cannot both pass. Two households sharing one paper receipt can still each claim it (Andy decides). A line naming the deal's competitor or another known brand is never proof and never offered for review. A negative trip id is a 400; a trip id the caller cannot use falls back to their current trip; only `trip_id IS NULL` is a receipt saved before trips. `/api/earnings` reports an item waiting for the shopper's OK as `needs_ok` (`needs_ok_count`, `needs_ok_receipt_id`) and Home links to that receipt once; a line waiting on a housemate's receipt reads `checking` for the swap's owner, since only the shopper who sent a receipt can answer it. Swipe delete and Penny's "remove" save the trip in the delete's transaction; a one-time step at the deploy puts acceptances cleared before trips into a trip of their owner's with no household.
- **ChatGPT re-checks** (PR 160). Claims made before this PR pay and settle as before (owner decision 2026-12-14; nothing sets them aside). A receipt without its transaction date or total proves nothing (`purchaseIdentified`). For the same-purchase check a receipt saved with no household counts as everyone's, and a claimed receipt whose total is gone (the account purge empties it) is matched on its date, so either is withheld rather than paid. The same-purchase check compares both claims' households: the receipt's, the acceptance's trip's, and the one the acceptance was made in (`swap_events.household_id`, recorded at accept), so a housemate who leaves, before or after a trip is saved and before or after the household claims, does not open the purchase to the household again. A receipt proves a housemate's acceptance only for the household it was sent in (`receipts.household_id`). The competitor the deal names, and its brand word alone, are honored at any length ("Jif", "JIF CRMY PEANUT BUTTER"); a known brand shorter than four letters is still ignored. Product and brand match whole words ("OAT MILK", "OATMILK", or joined to the brand), never inside a word ("GOAT MILK"). A trial is proven by its trial product and size; a BOGO needs its quantity (`trip_swaps.required_quantity`, at least two), from one line's printed quantity or further lines that each prove the product on their own; the claim's transaction locks, rechecks and reserves each further line for that claim (`receipt_line_items.unit_of_claim_id`, `reserveClaimUnits`), so two overlapping claims never count one box. Swipe delete, Penny's "remove" and clear lock the household's users rows before any list item; receipt images are claimed in sorted order; a receipt that cannot be stored answers 500 and checks nothing off.
- **Final three-model review** (PR 160, 2026-12-14). A purchase is named by its scope, its canonical date, its total and the offer claimed (the deal, or the offer's brand and product), never by the line text and price a model read, both in the same-purchase check (`samePurchaseClaimedSQL`) and in the purchase lock (`lockPurchaseClaims`), so a second photo read with a tax flag still pays once. The extraction stores the date as YYYY-MM-DD and the printed time as HH:MM, or nothing when unreadable. A fully_free rebate verifies and settles against the offer its trip froze at accept, never a later edit of the deal. Open acceptances made before the household was recorded at accept get their shopper's household once at the deploy; an acceptance whose household is still unknown withholds a purchase someone already claimed. The orphan step runs once, records no household, and skips deleted accounts and ended or paid rebates. Each further BOGO unit must prove the product itself, so "1.5 OZ" is never a second "15 OZ". Competitor and known-brand names match as whole words however spaced ("LA CROIX" is LaCroix), and the competitor counts even when it shares the offer's brand, unless the offer's own name contains it. A confirm locks its lines in one statement in id order, and a claim locks its line and units the same way; delete and clear read the household after locking its users.
- Tests: `receipt_trips*_test.go`, `receipt_rereview_test.go`, `receipt_codex_test.go`, `receipt_final_test.go`.
