# Groflo Brand Portal (frontend-brand)

> The B2B dashboard, served at `https://groflo.rallytasks.com/brand/` (`{APP_BASE_URL}/brand/`, owner decision 2026-12-13), where CPG brand managers create deals, view competitive intel, and fund their accounts.

## Architecture

- **Frontend**: React/TypeScript single-page app (`App.tsx` + components), Vite build
- **Backend**: Same Go server as consumer app, routes prefixed with `/brand/`
- **Auth**: Email/password with `brand_users` table (separate from consumer `users`)
- **Build output**: `../static-brand/`, built with Vite `base: '/brand/'` and served by Go under `/brand/` (`registerBrandPortal` in `brand_portal_static.go`) by the consumer app's one rule (`serveSPA` in `static_files.go`): built files as-is; dot paths, missing `/assets/` files and scanner extensions (`.env`, `.json`, `.zip` and the like) get 404; any other path gets `index.html`. Brand API routes are registered more specifically and always win. A `brand(s).*` host, if ever attached, still serves the portal at its root.
- **Session cookie**: `brand_session`, `Path=/brand`, so the consumer app on the same host never receives it.
- **Dev server**: `http://localhost:5174/brand/`, proxies the brand API paths to the Go backend at `:8080`

## Relationship to Consumer App (`frontend/`)

These are **two separate React apps** for **two separate audiences**:

| | Consumer App (`frontend/`) | Brand Portal (`frontend-brand/`) |
|---|---|---|
| **User** | Shoppers | CPG brand managers |
| **Design** | Mobile-first, Avenir font, warm tones | Desktop-first, system fonts, professional |
| **Auth** | Rally sign-in (Clerk) only | Email/password only |
| **DB tables** | `users`, `sessions` | `brand_users`, `brand_sessions` |
| **Port** | 5173 (dev) | 5174 (dev) |
| **Build dir** | `dist/` | `static-brand/` |

### What IS Shared
- Go backend (same binary, same DB)
- Database (brand portal reads from `swap_events`, `brand_deals`, etc.)
- Design principles (clean, minimal, trustworthy)
- TypeScript conventions (inline styles, no CSS framework)
- API patterns (`credentials: 'include'`, JSON bodies, error shapes)

### What is NOT Shared
- React components (no imports between `frontend/` and `frontend-brand/`)
- Design tokens (different color palette, different typography)
- Auth system (completely separate user tables and sessions)
- Build pipeline (separate Vite configs, separate `npm run build`)

## Design Tokens

The brand portal now uses the **canonical brand green** aligned with penny-brand-source.json:

```typescript
// Brand portal tokens (aligned with brand source 2026-03-09)
const BRAND = '#35644F'       // Canonical brand green (matches consumer app + website)
const BRAND_LIGHT = '#EEF7F2' // Light green for highlights (green-50 from brand source)
const TEXT = '#1A1A1A'         // Near-black for readability
const TEXT_SEC = '#666'        // Secondary text
const BORDER = '#E0E0E0'      // Light gray borders
const WHITE = '#FFF'
const BG = '#FAFAFA'           // Off-white background
const ERROR = '#D32F2F'        // Material red for errors
const FONT = "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif"
```

**Design philosophy:** Think Stripe Dashboard or Linear, not consumer mobile app. Information-dense, desktop-primary, professional. Brand managers use this on laptops during work hours.

## Screens

| Screen | Route State | Description |
|--------|-------------|-------------|
| `landing` | Unauthenticated | "Put your product on every grocery list" landing page |
| `login` | Unauthenticated | Email/password sign-in |
| `register` | Unauthenticated | Brand account creation |
| `dashboard` | Authenticated | Metric cards, daily chart, quick actions |
| `deals` | Authenticated | List of deals with status, stats, pause/resume/delete |
| `deal-detail` | Authenticated | One deal, money first (`DealCampaign`): status notice, the brand's funds strip (Added = Held for shoppers + Spent + Left to spend, Owed when owed) with Add funds, the billing line, the deal's statement, results (counts under 5 shoppers withheld by the server), the shopper's swap card preview, Pause new swaps / Resume; then budget and discount, performance, details, Export CSV, Delete |
| `create-deal` | Authenticated | Form to create a new swap deal |
| `intel` | Authenticated | Competitive Swap Intel — category search, swap-out data |
| `transactions` | Authenticated | Billing history, current balance |
| `deposit` | Authenticated | Add funds form |

## API Contract (Brand Portal Routes)

All routes prefixed with `/brand/`:

| Method | Path | Description |
|--------|------|-------------|
| POST | `/brand/register` | Create brand account |
| POST | `/brand/login` | Sign in |
| POST | `/brand/logout` | Sign out |
| GET | `/brand/me` | Current user + balance (`verified`, `verify_email_sent`) |
| GET, POST | `/brand/verify?token=` | From the verify email: GET shows a "Confirm my email" button, POST confirms |
| POST | `/brand/verify/resend` | Resend the verify email (signed in; 3 per hour, not within 10 minutes) |
| GET, POST | `/brand/unsubscribe?b=&s=` | Signed recap unsubscribe, no login: GET shows the button, POST opts out |
| GET | `/brand/dashboard` | Aggregate metrics (deals, swaps, spend). `?days=` is `7`, `30`, `90` or `all` (all time, also the default); anything else is 400 |
| GET | `/brand/deals` | List brand's deals with stats |
| POST | `/brand/deals` | Create a deal |
| PUT | `/brand/deals/:id` | Update deal (status, fields) |
| DELETE | `/brand/deals/:id` | Delete a deal |
| GET | `/brand/category-intel/:category` | Competitive intel for a category |
| GET | `/brand/transactions` | Transaction history |
| GET | `/brand/funding` | The brand's funds, one pool for all its deals: `collected_cents`, `spent_cents` (`fees_cents` + `rebates_paid_cents`), `held_cents`, `owed_cents`, `available_cents` |
| GET | `/brand/statement?deal_id=N` | One deal's money: `lines` (one per money event, newest first, with `change_cents` to the brand's funds; a payment the brand's deposits do not cover yet is `owed`), `swap_fee_cents`, `hold_cap_cents`, `funded`, `paused_for_funds`, `out_of_budget`, `receipt_by` (the deadline a shopper who swaps now is given, `swapReceiptBy`), and `accepted`, `proven` (verified receipts), `paid` (rebates paid), `cost_per_proven_cents` (null when under 5 shoppers) |
| POST | `/brand/deposit` | Add funds (Stripe Checkout). `Idempotency-Key` header required; a replay must name the same amount and deal (409 otherwise). Optional `deal_id` puts the deposit on that deal's statement, and Checkout returns to `?deposit=success&deal_id=N&attempt=<key>` |
| GET | `/brand/deposit-status?key=` | Whether the signed-in brand's deposit attempt is `pending` or `credited` (Stripe's webhook marks it). The deal page says "Payment received" only on `credited` |

Every signed-in brand reply carries `X-Groflo-Brand` (the brand id); `api()` drops a reply for another brand and starts over at sign-in. Every shopper count (Deals list, dashboard, daily charts, decline reasons, results) is `null` under 5 different shoppers, shown as "Fewer than 5" (`counts.ts`).

## Coding Standards

### TypeScript
- Inline styles (same as consumer app — no CSS-in-JS libraries)
- Functional components with hooks
- `api<T>()` helper for typed fetch calls
- Error handling: catch → display in form or in the screen's alert with Try again. A 401 during a signed-in session returns to the login screen (`onAuthLost`); sign-out remounts the app through `Root` so nothing from the old session stays in memory, and the portal stays locked if sign-out fails
- Dollar inputs are plain text, read with `parseDollarsToCents` (`money.ts`), never `parseFloat`
- Money is written with `formatCents` and changes with `formatChange` (`money.ts`); the deal page's words come from `campaign.ts`. Both are pure and tested beside them (`src/*.test.ts`)
- Every deposit goes through `useDeposit`: one attempt and `Idempotency-Key` kept in sessionStorage (`depositAttempt.ts`), one request at a time, Cancel drops a request in flight
- Data loads go through `latest()`, so only the newest answer for each kind of data is applied; a mutation (pause, resume, deposit) stays busy until its refresh is applied

### Component Structure
- Keep App.tsx as the router/layout shell
- Extract sub-components when they exceed ~100 lines
- Sub-components at bottom of App.tsx (like `CreateDealForm`, `IntelPanel`) are fine for now
- Extract to separate files when App.tsx exceeds ~1000 lines

### Patterns
- Screen navigation via `useState<Screen>` (same pattern as consumer app)
- Data loading via `useEffect` on screen change
- Forms: controlled inputs, `onSubmit` handlers, loading/error state
- `formatCents()` for all money display

## Testing

- `npm test` runs vitest with jsdom and Testing Library, set up as in `frontend/`. The pure helpers are tested in `src/*.test.ts`; `src/App.test.tsx` drives the portal against a fake server: Add funds (exact amounts, one `Idempotency-Key` per attempt, one request at a time, Cancel, "Payment received" only on the server's word), the sign-out lock, the `X-Groflo-Brand` check, deal switching, the deal page's figures and counts under 5. CI runs it in the `frontend-brand` job before the build
- Go backend tests cover brand portal API routes
- End to end: `frontend/e2e/brand-portal.spec.ts`, in the consumer app's Playwright run, against the portal the Go server serves at `/brand/` (build it first with `npm ci && npm run build`)

## What NOT to Do

- Do NOT import from `../frontend/src/` — the two frontends are independent
- Do NOT use the consumer app's design tokens (Avenir, #35644F, etc.)
- Do NOT add consumer features to the brand portal
- Do NOT share React components between the two apps
- Do NOT bolt brand portal screens onto the consumer App.tsx
