# Thriftly Product Roadmap

> **GUARDRAIL: Never delete items from this roadmap without explicit approval from the founder.** Items that are completed or deprioritized should be moved to the appropriate section (Completed, Nice-to-Have, or Not In Scope) — never removed. Always prompt before modifying priority order.
>
> **See also:** `TECH_DESIGN_PENNY_SWAPS.md` — detailed technical design document for the Penny Swaps MVP with full database schemas, API contracts, pipeline architecture, fraud prevention checklist, and evidence retention policy. Based on 3 focus group panels (18 total participants).

---

## CEO Panel Priority Reset (2026-03-09)

Strategic direction from founder + CEO panel focused on three gates: First-5-Minutes Magic, 11-Star Moment ("You never ask 'Did you get milk?' again"), and Data Flywheel compounding.

Items 1, 2, 3, 4, 7 and 9 moved to Completed, and items 5, 6, 10 and 11 to Not In Scope, on 2026-12-13. Item 8 stays.

### P2 — Hold Until P0/P1 Validated (Do Not Start)

8. **F3: Auto-Learn Store Department Order** — P2, Size M
   - [x] department_order_events table tracks check-off sequence per store
   - [x] GET /api/list/department-order returns learned order after 3+ trips
   - [x] Frontend uses learned order with opacity transition on store switch
   - [x] "Reorder list by how I shop" toggle in Penny Settings
   - [x] One-time Penny chime-in when order activates per store
   - [x] store_order_enabled user setting (default on)
   - Source: User feedback F3 (2026-03-08)
   - Gates: Passes G3 (check-off sequence data compounds per store)
   - **Status:** Done
   - **Owner:** Product + AI + UX Designer
   - **Note (2026-12-13, backlog-prune panel):** this does not work yet. No code writes `shopping_trips.store_id`, so aisle-order events save an empty store and the per-store order never forms (BACKLOG, "Found by the backlog-prune panel").

### Saved Lists — UX Research Findings (March 2026)

> Research insights from saved lists UX analysis. These inform implementation of items 9, 10, and 11 above.

- **Household-scoped saved lists: audit needed.** The read path may already work via `householdItemsWhereClause` (household members see each other's lists), but creation and update paths need verification — confirm that saved lists created by one household member are visible/loadable by others.
- **Fork/copy is the unanimous inter-household sharing model.** Nobody wants live-linked lists across households. When sharing a saved list externally, the recipient gets a copy they own. Changes to the original do not propagate.
- **Merge should be default load behavior (78% of users), not replace.** When loading a saved list into the active list, merge items (add missing, skip duplicates) and show a summary ("Added 8 items, 4 already on list"). Do not silently replace the active list.
- **Don't impose list categories — keep freeform names.** Users name lists however they want ("Costco run", "Taco Tuesday", "Mom's birthday dinner"). Auto-detect store from list name where possible (e.g., "Costco run" → associate with Costco) but never force categorization.

---

## Focus Group Findings

> Detailed findings from 3 focus group panels (24 participants total) are in `FOCUS_GROUPS.md`. Full technical design in `TECH_DESIGN_PENNY_SWAPS.md`.

| Panel | N | Key Finding |
|---|---|---|
| Grocery Shoppers | 6 | 3 declines = permanent suppression; store-specific pricing required; swaps in planning mode only |
| Receipt Specialists | 6 | Textract + Claude two-stage pipeline; 7-year retention; pHash dedup as MVP fraud defense |
| CPG Brand PMs | 18+6 | Challenger brands pay $1-2/swap immediately; self-serve for non-enterprise; Competitive Swap Intel is the killer brand acquisition feature |

---

## Swap Types Strategy (Product Team + Focus Group Convene, March 2026)

Three swap types were evaluated across 3 rounds with the full product team and 7-person customer panel.

### Priority Ranking

| Priority | Swap Type | Rationale |
|---|---|---|
| **P0 — Ship First** | **SKU-Level Swap** | Highest user value, lowest complexity, lowest trust risk, cleanest analytics. 7/7 panel acceptance. |
| **P1 — Ship Second** | **Brand-Level Swap** | Natural upsell, higher revenue per campaign. 5/7 accept with per-item control. Requires product taxonomy. |
| **P2 — Rethink** | **Department Placement (CPM)** | Must be redesigned as "Deals" feature, NOT a swap. 4/7 reject, 2/7 deal-breaker. Highest trust risk. |

### Key Findings
- **SKU swaps** feel like a helpful friend's recommendation. Inline card below matched item with price comparison + "Sponsored" label.
- **Brand swaps** triggered when 3+ items from same brand detected. Must have per-item review (not blanket swap). Per-user, not per-household.
- **Department placement** is fundamentally advertising, not a swap. Must never be called a "swap." Redesign as optional "Deals near you" section with strict frequency caps (1/session, 2/week).

### Critical UX Rules (from panel)
1. "Sponsored" label visible on all paid swap cards — non-negotiable
2. Attribute matching required (organic, allergen-free, size) — not just category
3. Global swap opt-out toggle in Settings
4. Declined swaps never reshown in same session
5. Swaps are app-only for v1 (no SMS/email swap flow)
6. Per-user preferences, not per-household

### Red Flags
- Department placement erodes Penny's core value proposition (Marcus: "deal-breaker, I'll delete the app")
- "Equivalent" is subjective — brand-defined equivalence must validate on key attributes
- Household members can be confused by accepted swaps — make swap origin clear

The convene's backlog moved on 2026-12-13: its decline-reason and 3-decline lines shipped with M1 (see Completed), and the rest is in Not In Scope.

### Extended Swap Types (Sprint 3, March 2026)

Evaluated 10 swap types across product team + 7-person customer panel. Three new types shipping this sprint:

| Rank | Swap Type | Ship When | Revenue/Swap | Description |
|------|-----------|-----------|-------------|-------------|
| 1 | **SKU-Level** | **SHIPPED** | $1.50 | Replace item with competitor alternative |
| 2 | **Trial Size** | **Sprint 3 (schema shipped)** | $1.00-1.50 | Free sample alongside original item (no swap needed) |
| 3 | **Seasonal** | **Sprint 3 (schema shipped)** | $2.00-3.00 | Time-boxed deal with deadline display |
| 4 | **BOGO** | **Sprint 3 (schema shipped)** | $2.50-3.00 | 2x product for price of 1 competitor |

**Key insight:** Trial Size has highest expected acceptance rate (>20%) because user keeps original item. Zero risk = easiest yes.

Rows 5 to 10 moved to Not In Scope on 2026-12-13.

---

## Priority Order (Groomed March 2026)

| # | Item | Size | Phase | Priority | Rationale | Status |
|---|------|------|-------|----------|-----------|--------|
| 1 | **M3. Swap Admin Tooling** | S | 1 | P0 | Enables M1 — Andy seeds first 10 deals manually. Ship first so deals exist before swaps code lands. | **Done** (admin CRUD for deals, performance metrics) |
| 2 | **B11 + B14. Swap safety bugs** | S | 1 | P0 | Budget race condition (B11) + rebate farming (B14) = swap accept is exploitable. **Must fix before M1 ships.** | **Done** |
| 3 | **M1. Penny Swaps v0** | L | 1 | P0 | Core revenue mechanism. Nothing else matters without this. Depends on M3 + B11/B14. | **Done** (matching, SwapCard, accept/decline, budget, suppression, auction, frequency cap, allergen hard-filter) |
| 4 | **M2. Fix Sharing & Invite Flow** | M | 1 | P0 | Distribution channel for swaps — broken sharing = no growth. Parallel with M1. | **Done** |
| 5 | **Sentry integration** | XS | — | P0 | 2 hours. Required before Stripe webhooks go live. De-risks everything after. (Buy-vs-Build: BUY NOW) | **Done** |
| 6 | **PostHog integration** | S | — | P0 | Half day. Replaces custom analytics in handlers_admin.go. Needed to measure swap acceptance rates. (Buy-vs-Build: BUY NOW) | **Done** |
| 7 | **R5. E2E Tests** | M | 2 | P1 | Brand portal + payments need E2E coverage. Moved up — ship before M4, not after. | **Done** — 88 tests, 10 spec files, all passing |
| 8 | **R1. Conversational Onboarding** | L | 2 | P1 | Activation gate — swaps only fire when users have items on list. | **Done** (Sprint 3 — server-side flags, refined prompts) |
| 9 | **M4. Brand Portal v0** | L | 2 | P0 | Self-serve brand sign-up = revenue without Andy on every call. Depends on R5. | **Done** (Sprint 4) |
| 10 | **M5. Stripe Payment** | M | 2 | P0 | Proof of willingness to pay. Depends on Sentry (#5) for webhook reliability. | **Done** (Sprint 4) |
| 11 | ~~**B12. Admin DELETE deals FK failure**~~ | XS | — | P1 | ~~Quick fix. Admin can't delete deals.~~ Soft-delete fix shipped. | **Done** |
| 12 | **B13. BrandDeal struct missing columns** | S | — | P1 | Admin can't view/edit price comparison fields. Blocks swap quality. | **Done** |
| 13 | **B15. daily_budget_cents misnomer** | XS | — | P2 | Rename to total_budget_cents or implement daily reset. Low urgency but confusing. | **Done** |
| 14 | **R3. Done Shopping Flow** | M | 3 | P1 | Retention + natural trigger for receipt scanning (M7). | **Done** (Sprint 3 — summary, save list, confetti) |
| 15 | **M7. Receipt Reading** | L | 3 | P1 | Closes attribution loop. Consider Veryfi for OCR layer (Buy-vs-Build: BUY LATER). | **Done** (backend + ReceiptScreen UI: list/detail views, confidence badges, user confirmation flow, swap verification) |
| 16 | **M9. Brand Dashboard v2** | S→M | 3 | P2 | **Scope reduced** — Metabase handles most reporting. Competitive Intel, purchase verification funnel, date range filter, CSV export, weekly digest all shipped. | **Done** |
| 17 | **R2. Trip Planner Discoverability** | S | — | P3 | Quality of life, quick win. Do when there's a spare afternoon. | **Done** (Sprint 4) |
| — | ~~R4. SSE Real-Time Updates~~ | — | — | — | **Replaced by Pusher/Ably** (Buy-vs-Build: BUY NOW). No longer a build item. | **Done**: built in-house as `GET /api/list/stream` (see Completed, 2026-12-13) |
| 18 | **R6. Codebase Refactor** | L | — | P2 | Split monolithic files (App.tsx, handlers), extract middleware, shared styles, API layer. Do incrementally between sprints. | **Mostly Done** (API layer ✅, error handling ✅, hooks ✅ (5 extracted), test helpers ✅, shared styles ✅, middleware ✅, test org ✅, file splitting ✅; remaining: request types) |
| 19 | **R7. UX Overhaul** | L | — | P1 | Design system, dark mode, bottom tabs, screen transitions, optimistic updates, offline support. Dedicated sprint after revenue stabilizes. | **Mostly Done** (dark mode ✅, bottom tabs ✅, transitions ✅, a11y ✅, font scaling ✅, code splitting ✅; remaining: Penny avatar expressions) |
| 20 | **Saved List Sharing via Link** | M | — | P1 | Extend shared_links with saved_list_id, fork/copy model, view without auth, merge/save actions for authenticated users. Passes all 3 gates. | **Done** on the server (G3, 2026-04-13; see Completed) |
| 21 | **Saved List Discovery Nudges** | M | — | P2 | Post-trip save prompt, repeat-item detection, new member onboarding. Must persist dismiss state per notification safety rules. | Not In Scope (2026-12-13) |
| 22 | **Auto-Generated "Your Regulars" List** | M | — | P3 | System-maintained saved list from purchase frequency (3+ sessions, 60%+ overlap). Pure Gate 3 data flywheel feature. | Not In Scope (2026-12-13) |

### What changed (March 2026 groom)
- **M3 moved to #1** — deals must exist before swap code ships. M1 depends on M3, not the other way around.
- **B11 + B14 promoted to P0** — swap accept has a budget race condition and no rebate farming dedup. Exploitable on day 1 if unfixed.
- **Sentry + PostHog inserted at #5-6** — both are half-day or less, both de-risk everything after. Do them in the gap between Phase 1 and Phase 2.
- **R5 (E2E tests) moved up to #7** — before brand portal, not after. Shipping payments without E2E is asking for trouble.
- **Bugs B12, B13, B15 given explicit priority slots** — were buried in Bugs section. Now visible in the backlog.
- **M9 scope reduced** — Metabase handles most reporting. Only custom views (Competitive Intel, purchase funnel) need code.
- **R4 dropped from backlog** — replaced by Pusher/Ably buy recommendation.

---

## Key Metrics — Revenue is the North Star

### Weekly Scorecard

| Metric | Week 2 Target | Week 4 Target | Week 8 Target | Kill Threshold |
|--------|---------------|---------------|---------------|----------------|
| **Swap revenue (total $)** | $0 (building) | $50 | $500/mo run rate | < $100/mo at wk 8 |
| **Paying brands** | 0 | 3 | 10 | < 3 at wk 8 |
| **Swap acceptance rate** | — | >= 8% | >= 12% | < 5% at wk 4 |
| **Swaps offered/day** | 5 (test) | 50 | 200 | < 20/day at wk 8 |
| **Brand portal sign-ups** | 0 | 5 | 20 | < 5 at wk 8 |
| **Average deal size (deposit)** | — | $100 | $200 | < $50 |
| **List sharing rate** | 50% | 50% | 60% | < 25% |
| **Invite → join conversion** | >= 30% | >= 35% | >= 40% | < 15% |
| **Receipt verification rate** | — | — | >= 20% of swaps | < 5% at wk 8 |

### Revenue Model

```
Revenue per swap = $1.50 (Founding Brand rate: $1.00)
Brand pays on acceptance (deducted from pre-funded balance)
Receipt-verified premium: $2.50/swap (Phase 3)

Break-even math:
  200 swaps/day × $1.50 × 30 days = $9,000/mo gross
  Target: 200 swaps/day by week 8
```

---

## Quick Wins — Overnight / Low-Supervision Tasks

> Small, self-contained tasks that can be completed with minimal/no supervision. Good for overnight runs.


### Completed Quick Wins (March 2026)
- ~~GitHub Actions CI~~ — `.github/workflows/ci.yml` created: Go tests + frontend build on every PR
- ~~Haptic feedback on check/uncheck~~ — `navigator.vibrate(10)` on item toggle
- ~~Pull-to-refresh on list~~ — touch gesture triggers list re-fetch
- ~~"Added just now" timestamp~~ — relative timestamps on recent items, fade after 1 hour
- ~~404 page~~ — unknown routes redirect to home with toast
- ~~Loading skeleton~~ — shimmer animation during list fetch
- ~~Help / Bug Report~~ — "Need help?" link in profile with FAQ + bug report form
- ~~User profile photo~~ — Camera/upload button on profile screen, shows avatar in nav and household lists
- ~~Accessibility audit~~ — `aria-label` on interactive elements, WCAG AA color contrast, VoiceOver/TalkBack tested
- ~~Expand Go test coverage~~ — Partially done (Sprint 5 — brand portal tests added, more integration tests needed)
- ~~Swaps indicator + transaction screen~~ — Header shows "$X.XX swaps" (tappable), opens full Swaps screen with summary cards (Total/Pending/Paid), time filter pills, transaction history with receipt upload per rebate. New `GET /api/earnings`, `POST /api/earnings/{id}/upload` endpoints. 12 Go tests. Files: `handlers_earnings.go`, `EarningsScreen.tsx`, `App.tsx`, `models.go`, `db.go`, `server.go`.
- ~~Profile page duplicate fix~~ — Name and phone appeared twice (static display under avatar + editable fields). Removed static display, kept editable fields only.
- ~~Clear list confirmation UX~~ — Backend no longer auto-deletes checked items on "clear list" command. Frontend presents unambiguous options: "Clear N checked items" / "Clear entire list (N items)" / "Cancel". All buttons state exactly what they do.

---

## Bugs

### Open

_none_ (B19 to B25 moved to Completed below, 2026-12-13)

### Completed (March 2026)
- ~~**B21. "I couldn't understand that" on parse failure**~~ — Fixed: fallback adds raw text as item, async re-enrichment retries categorization. Files: `handlers_parse.go`.
- ~~**B22. "Large" treated as user's name**~~ — Fixed: name detection now requires grocery noun, not just modifier words. Files: `useChatState.ts:152-163`.
- ~~**B23. Department emoji shown instead of item-specific**~~ — Fixed: SW v6 cache bust + backfill re-computes ALL item emojis. Files: `schema.go`, `frontend/public/sw.js`.
- ~~**B24. Permanent loading spinner on list**~~ — Fixed: setListLoading(false) on reloadList failure. Files: `App.tsx:1189`.
- **B25. User confusion — "What do I do next?"** — New user didn't understand app purpose. Need better onboarding UX — clearer value prop, first-run tutorial, or contextual hints. See screenshot `~/Desktop/bugs/Screenshot 2026-03-14 at 7.33.51 AM.png`.
  - Fixed: the first-run empty state shows Penny, one instruction and three example lists to tap (`App.tsx`). Confirmed 2026-12-13 by the backlog-prune panel.
- ~~**B19. SQL NULL-scan audit**~~ — Fixed.
- ~~**B20. Defensive COALESCE sweep**~~ — Fixed.
- ~~B18. Clear List buttons appear before Penny finishes typing~~ — Fixed: added `!pennyTyping` guard to button visibility, changed `handleClearList()` to `handleClearList(true)` for full clear. Files: `PennyBar.tsx:118`, `App.tsx:1364`.
- ~~B13. `BrandDeal` struct missing 9 price/why columns~~ — Fixed: expanded struct in Sprint 3 to include price comparison and why-bullet fields. Admin API and form fully support viewing/editing. Files: `models.go:152-165`, `handlers_admin.go:379`, `App.tsx:437-443`.
- ~~B15. `daily_budget_cents` never resets~~ — Fixed: added `total_budget_cents` column with data migration in Sprint 3, updated all Go code. JSON tag kept for backward compat. Files: `db.go:614`, `handlers_admin.go`, `handlers_list.go:578`, `main_test.go`.
- ~~B17. No per-campaign swap limit~~ — Fixed: same user could accept the same deal multiple times across different items, earning multiple rebates from one campaign. The B14 dedup only checked same deal+item within 1 hour. Fix: added lifetime per-user-per-campaign check on both the offer side (`checkDealsForItems` skips already-accepted deals) and accept side (hard 409 enforcement). Files: `handlers_list.go`.
- ~~B16. NPS survey shows on every page reload~~ — Fixed: `useEffect` called `/api/nps/check` on every `screen` change to `'home'`, and dismissing the modal had no persistence. After dismiss or submit, navigating away and back re-triggered the survey. Fix: added `useRef` gate so the check runs at most once per mount, plus `sessionStorage` flag on dismiss/submit so it never re-prompts within the same browser session. Files: `frontend/src/App.tsx`.
- ~~B11. Budget TOCTOU race in swap accept~~ — Fixed: budget check moved inside transaction with atomic conditional `UPDATE ... WHERE budget_spent_cents + ? <= daily_budget_cents`. Files: `handlers_list.go`.
- ~~B12. Admin DELETE deals FK failure~~ — Fixed: soft-delete (`status='deleted'`) instead of hard DELETE, preserving FK references from `swap_events`/`swap_rebates`. Files: `handlers_admin.go`.
- ~~B14. No rebate farming dedup on swap accept~~ — Fixed: dedup check prevents repeated accepts for same deal+item within 1 hour. Returns 409 Conflict on duplicates. Files: `handlers_list.go`.
- ~~B8. Non-numeric item ID returns plain text error~~ — Fixed: all ID parsers in `handlers_list.go` and `handlers_saved_lists.go` now use `writeJSON()`. 9 tests added.
- ~~B1. `/api/*` unknown paths return 200 HTML instead of 404 JSON~~ — Fixed in `server.go`
- ~~B2. No Open Graph meta tags on referral/invite links~~ — Fixed: `serveWithOGTags()` in `utils.go`, OG tags in `index.html`
- ~~B3. Silent household switch on join~~ — Fixed: warning returned in `handleJoin`
- ~~B4. DELETE returns 200 on nonexistent/cross-user items~~ — Fixed: `RowsAffected()` check
- ~~B5. `quantity` ignored in direct `POST /api/list`~~ — Fixed: `Quantity` field added
- ~~B6. 405 Method Not Allowed responses are plain text~~ — Fixed: uses `writeJSON()`
- ~~B7. Burning invite codes on no-op joins~~ — Fixed: already-in-household check
- ~~B9. No PWA manifest~~ — Fixed: `manifest.json` created, linked in `index.html`
- ~~B10. Clearing list compacts departments instead of empty state~~ — Fixed: `?all=true` param for full clear

---

## Learning Loops — 5-Level Intelligence System (Product Team + CEO Panel, March 2026)

> Full strategy document: `LEARNING_LOOPS_STRATEGY.md`. Designed by product team convene (7 roles) and validated by 6 unicorn CEO panel. Goal: make Penny smarter every day across 5 nested levels.

The overview, the foundation and levels 1, 2, 3 and 5 moved to Completed on 2026-12-13. Level 4 stays here because its store-aware prices never run.

### L4: Location Learning (Phase 3 — Requires Receipt Scale)

- [x] Store directory from receipt data ✅ `stores` table + `upsertStore()` + `GET /api/stores` with search/chain filter
- [x] Per-store product pricing (moving averages) ✅ `GET /api/stores/{id}/price-averages` with product/brand filters, AVG/MIN/MAX/count
- [x] Store-aware swap card pricing ("At YOUR Kroger: $3.48") ✅ `getStorePrice()` + `getUserActiveStoreID()` enrich swap cards with real store prices and store name
- [x] Regional swap performance aggregation ✅ `GET /api/admin/regional-swaps` — offered/accepted/declined by state, admin-only
- [x] Price comparison across user's stores ✅ `GET /api/price-compare?product=&brand=` — compare prices across all stores, sorted cheapest first
- **Note (2026-12-13, backlog-prune panel):** store-aware swap prices never run. `getUserActiveStoreID` reads `shopping_trips.store_id`, which no code writes (BACKLOG, "Found by the backlog-prune panel").

### Privacy & Safety Requirements

- "Learn from my choices" toggle gates ALL learning — users with this OFF get zero tracking
- Preference reset hard-deletes all learning data (not soft-delete)
- Allergen filtering is a SAFETY feature — zero tolerance, hard-filter before any swap suggestion
- Brand-level aggregates require min 5 users per cohort (no de-anonymization)
- All learning tables have user_id FK for cascading delete (CCPA/GDPR readiness)

---

## CEO Panel Strategic Recommendations (March 2026)

> 6 unicorn CEO/founders reviewed the learning loop strategy. Full analysis in `LEARNING_LOOPS_STRATEGY.md`.
> Key insight: **Thriftly's long-term value is in the data generated by swap interactions, not the swap fee itself.**

Tiers 1 to 3 moved to Completed on 2026-12-13, except category-tiered swap pricing, which is in Not In Scope.

### Unanimous Panel Recommendations

1. Better targeting first, then more volume — acceptance rate is the north star
2. Competitive Swap Intel is the killer B2B acquisition feature
3. Receipt data unlocks store-level intelligence (more strategic than just attribution)
4. Household is the atomic unit — track MAH (Monthly Active Households), not just MAU
5. Never let brands control Penny's voice — brand copy = guardrails, not scripts

---

## Buy-vs-Build — Scope Reduction (March 2026 VC Panel Review)

> Evaluated by a panel of 6 unicorn VCs. Full analysis in `pitch deck/Buy-vs-Build-Evaluation.docx`.
> Goal: get commodity infrastructure off the founder's plate so all build time goes to swap economics.

The BUY NOW and BUY LATER rows moved on 2026-12-13: Sentry, PostHog, SSE and Clerk to Completed; Metabase and Veryfi to Not In Scope.

### KEEP BUILDING — Core IP, never outsource

| Area | Why |
|------|-----|
| **Penny AI brain** (penny.go) | Claude integration for parsing, suggestions, personality — the soul of the product |
| **Swap marketplace** (handlers_list.go) | Deal matching, suppression, budget tracking, rebate ledger — the business model |
| **Brand portal** (M4) | Self-serve brand UX is the product for B2B side (use Metabase for analytics layer underneath) |
| **Competitive Swap Intel** | The FOMO engine — custom view even if rest of brand dashboard is Metabase |

### NOT Databricks

Databricks is enterprise data lakehouse tooling ($10K+/yr, requires a data engineer). PostHog + Metabase covers all analytics and reporting needs through $5M ARR for $0-5/mo.

### Total scope reclaimed: ~5-7 weeks of build time + ongoing maintenance

---

## Nice-to-Have (Low Priority — May Revisit)

_none_ (moved 2026-12-13: Cloudflare CDN and the Savings Share Card to Completed, the rest to Not In Scope)

---

## Future (On Roadmap — Distant)

- **F12: Brand Market Intelligence Dashboard** — Show brands aggregated, anonymized demand signals from consumer shopping lists. "Shoppers added [Ketchup] 340 times this week. Top brands: Heinz (180), Hunt's (90), Primal Kitchen (42), Other (28)." Each row has a "Make Offer" button that pre-fills the create deal form with competitor product and category. Passes Gate 3 (demand signals = core data flywheel for B2B). Requires privacy review — aggregate counts only, no PII, minimum threshold (e.g., 10+ adds before showing). Size L, P2.

---

## Completed

> Moved here on 2026-12-13 by the backlog-prune panel. Three independent seats (C = Claude, X = ChatGPT, G = Gemini) reviewed the roadmap. An item moved only when two or more seats flagged it and the code on `main` or an owner decision confirmed it. One line per item says why. The full text follows, unchanged except that its headings are one level lower.

| Item | Why it is complete | Seats |
|---|---|---|
| R8. Codebase Simplification, Sprints 1 to 5 | All five sprints are marked done and the split files exist (`handlers_parse.go`, the five state hooks, the admin tabs, `BottomSheet.tsx`, `schema.go`). | C X G |
| CEO Directive: Vibeflourishing Embed (P0-ZERO) | `/embed` is served with its own frame-ancestors policy (`server.go`). | C X G |
| 1. First-5-Minutes Onboarding Rewrite | Every box is checked. The `onboarding_v2` A/B test it started still runs, and Penny's third-item invite does not open on Home (FIX_LIST row 50, in PR 169). | C X G |
| 2. 11-Star Moment Narrative Lock | `11_STAR_NARRATIVE.md` and the shipping gates exist. The deck and website hero are a CEO task outside the repo. | C X |
| 3. Data Flywheel Documentation | `DATA_FLYWHEEL.md` and the retention targets exist. | X G |
| 4. Design Drift Fixes | The color and font fixes are done. Device QA belongs to the QA pass (PR 167). | C X G |
| 7. F1: UX Friction Audit | Auto-submit (3 seconds since PR 162), swipe-to-check and the commodity fast-track ship. | X G |
| 9. Saved List Sharing via Link | The server shipped as G3 on 2026-04-13 (share, copy, merge). `SharedListScreen` has no copy or merge button yet (BACKLOG). | C X G |
| M1. Penny Swaps v0 | Matching, the swap card, accept and decline, budget, suppression and the allergen hard filter ship. Decline reasons and 3-decline suppression (the convene backlog's first line) live in `swap_events` and `swap_suppressions`. | X G |
| M2. Fix Sharing & Invite Flow | Invite links, the QR, consent before a household switch, `referral_source` and an editable list name ship. The SMS notice is gone; household web push replaces it (owner decision). | C X G |
| M3. Swap Admin Tooling | Admin deal CRUD and performance ship. Deals pause when their money runs out (PR 161). | C X G |
| M4. Brand Portal v0 | Served at `/brand/` (owner decision 2026-12-13) with email verification, deals, intel and the founding badge. The corporate-email domain check was never built. | X G |
| M5. Stripe Payment Integration | Checkout deposits, an authenticated idempotent webhook, a statement, and deals that pause at $0 (PR 161). The low-balance email was never built (BACKLOG). | C X G |
| M7. Receipt Reading for Purchase Verification | The scanner, review, abbreviation learning and swap verification ship. Superseded: Anthropic reads receipts (no Textract), images are not kept (no 7-year retention), proof ties a receipt to a trip (no perceptual hash), and no fraud rate is published. | C X G |
| M9. Brand Dashboard v2 | The funnel, trends, CSV export with a five-shopper floor, weekly digest and date filters ship. | X G |
| R1. Conversational Onboarding via Penny | Progressive onboarding through Penny ships. Its SMS steps are gone. | X G |
| R3. Full "Done Shopping" Flow | The summary, saving to My Groceries, clearing checked items and the receipt prompt ship. The confetti is gone (one interruption at a time, PR 159). | X G |
| R4. Server-Sent Events | Built as `GET /api/list/stream` with reconnect and catch-up (its own "As built" note). | C X G |
| R5. End-to-End Tests (Playwright) | Playwright runs in CI. | X G |
| Quick Wins: Error monitoring (Sentry) | Sentry runs in the Go server and the frontend. | C X G |
| Quick Wins: Expand Go test coverage | The whole Go suite runs on PostgreSQL in CI. Its SMS parts are void. | C G |
| Learning Loops: overview, foundation, L1, L2, L3, L5 | Shipped in `handlers_learning*.go`, `handlers_brand.go` and `metrics_jobs.go`. Learning off means off since PR 163. L4 stays in the roadmap: its store-aware prices never run. | X G |
| CEO Panel Tiers 1 to 3 | Swap interaction fields, the category taxonomy, household savings, competitive intel, the preference predictor, propagation tracking, the store schema, category reports, alerts and bid scoring ship. Category-tiered pricing is in Not In Scope. | X G |
| Buy-vs-Build: Sentry, PostHog, SSE, Clerk | All four are in use. | C X G |
| R6. Codebase Refactor | Every box is checked. | X G |
| R7. UX Overhaul | Every box is checked. Superseded: dark mode (removed 2026-11-04), the bottom tab bar (now `NavMenu`), and celebration moments (one interruption at a time). The design system is partial (tokens in `styles.ts`). | C X G |
| Nice-to-Have: Cloudflare CDN | Production runs behind Cloudflare (`cloudflare_ips.go`). | C G |
| Nice-to-Have: Savings Share Card | `WrappedCard` makes and shares a 1080x1350 image. | X G |
| Not In Scope: Postgres migration | Done on 2026-04-13. PostgreSQL is the only database. | C X G |
| Not In Scope: Monorepo consolidation | The marketing site moved into `marketing/` on 2026-04-13. Vibeflourishing stays separate. | C X G |

### R8. Codebase Simplification — TOP PRIORITY (2026-03-14)

> **CEO directive: simplify the codebase.** Multi-sprint initiative. Product team convened; plan reviewed.
> Goal: reduce cognitive load, improve maintainability, eliminate dead code, and make the codebase approachable for new contributors.

#### Sprint 1: Backend — Split Monolithic Handlers (P0) — **Done**

- [x] **Split `handleParseAndAdd()` (837 → 65 lines)** — Extracted `handleSwapAction()`, `handleReceiptScan()`, `handleTextCommand()`, `handleImageParse()`, `enrichAddedItems()`, `executeLoadSavedList()`, `executeDeleteSavedList()`, `loadSavedListIntoActive()` into `handlers_parse.go`.
- [x] **Split `handlers_brand.go` (2,084 → 1,455 lines)** — Extracted `handlers_brand_auth.go` (286 lines) and `handlers_brand_payments.go` (365 lines).
- [x] **Extract error response helpers** — `writeBadRequest`, `writeConflict`, `writeNotFound`, `dbError`, `decodeJSON`, `requireMethod` in `utils.go`. 144 call sites updated across 17 files.

#### Sprint 2: Backend — Consolidate & Clean (P0) — **Done**

- [x] **Split `handlers_settings.go` (995 → 614 lines)** — Extracted `handlers_nps.go` (128 lines) and `handlers_referral.go` (263 lines).
- [x] **Delete dead code** — Removed `NavigationMenu.tsx` (unused since BottomTabBar). Audited `models.go` — no unused struct types.
- [x] **Split `handlers_list.go` (1,903 → 1,139 lines)** — Swap/parse logic moved to `handlers_parse.go` (751 lines).

#### Sprint 3: Frontend — Extract App.tsx State (P1) — **Done**

- [x] **Extract `useAuthState()` hook** — `phone`, `code`, `loading`, `checking`, `isOffline` + related handlers.
- [x] **Extract `useListState()` hook** — `items`, `selectedItem`, `editForm`, `itemHistory`, `newItemIds` + related handlers. (346 lines)
- [x] **Extract `useChatState()` hook** — `chatText`, `chatLoading`, `homePennyText`, `homePennyTyping`, `homePennyBtns`, `pennyChimeIn` + related handlers. (577 lines)
- [x] **Extract `useSettingsState()` hook** — all `settings*` state, `loadSettings()`, debounced save logic.
- [x] **Extract `useSwapState()` hook** — `lastAdded`, `lastSkipped`, `showReviewSheet`, `pennyDisambig` + related handlers.

#### Sprint 4: Frontend — Component Cleanup (P1) — **Done**

- [x] **Split `AdminScreen.tsx` (1,162 → 253 lines)** — Extracted 8 tab components: OverviewTab, BusinessMetricsTab, ChurnRiskTab, CohortsTab, MarketplaceHealthTab, FeedbackTab, Sparkline, types.
- [x] **Create generic `<BottomSheet>` component** — Shared primitive created. ActionSheet, ReviewSheet, TripPlannerSheet all use it. ItemEditSheet still has its own overlay (low priority — it's a complex sheet with custom layout).
- [x] **Delete `NavigationMenu.tsx`** — Done in Sprint 2.

#### Sprint 5: Backend — Schema & Query Cleanup (P2) — **Done**

- [x] **Extract `schema.go`** — Moved `initDB()` + 7 seed/backfill functions from `db.go` (3,514 → 1,292 lines) into `schema.go` (2,233 lines).
- [x] **Split `coverage_boost_test.go` (7,552 → 4,295 lines)** — 153 domain-specific tests moved to 10 domain files. Created `parse_test.go` (28 tests) and `feedback_test.go` (3 tests).

#### Rules
- No endpoint changes (paths, methods, request/response shapes)
- No feature removal
- No database table/column drops
- All tests must pass after each sprint
- Each sprint is independently shippable

---

### CEO Directive: Vibeflourishing Embed — TOP PRIORITY (2026-03-09)

> **⚠️ THIS IS THE #1 P0. Nothing else ships until this is done.**
> CEO directive: vibeflourishing.com (the live pitch deck) needs to embed PennyAI directly via iframe. The embed infrastructure is built and waiting. PennyAI is the blocker. This unblocks the Anthology Fund pitch — it is fundraise-critical.

#### P0-ZERO — Vibeflourishing Live Embed (DO FIRST — Before All Other P0s)

0. **Enable iframe embedding for vibeflourishing.com** — The live pitch deck at vibeflourishing.com has a Demo/Live toggle ready to show PennyAI live inside the deck. Currently blocked because PennyAI returns `X-Frame-Options: DENY` on all routes.
   - [x] **Add `/embed` route** — Serve a self-contained, embeddable version of the PennyAI shopping list (can be read-only demo data or sandbox mode). Must be functional within a 300px+ iframe.
   - [x] **Update `X-Frame-Options` on `/embed` route only** — Replace `DENY` with `Content-Security-Policy: frame-ancestors 'self' https://vibeflourishing.com https://vibeflourishing-production.up.railway.app`. Keep `DENY` on all other routes (no security regression).
   - [x] **Add CORS header on `/embed`** — `Access-Control-Allow-Origin: https://vibeflourishing.com`
   - [x] **Test** — `curl -I https://app.thrift.ly/embed | grep -i frame` should NOT show `DENY`
   - [x] **Notify vibeflourishing** — Once deployed, vibeflourishing team flips `available: true` in server.js line 1217
   - **Owner:** Andy (CEO directive — do this personally, do not delegate)
   - **Timeline:** IMMEDIATE. Next coding session. Before any other work.
   - **Blocks:** Anthology Fund pitch deck going live with real product demos
   - **Why this matters:** Investors seeing a live, working product inside the pitch deck is the single strongest signal of execution speed. Hardcoded mockups undermine the "we ship fast" narrative.

---

### From CEO Panel Priority Reset

#### P0 — Block Release Until Done (Next 2 Weeks)

1. **First-5-Minutes Onboarding Rewrite** — New users must feel "this just works" in <5 minutes with zero clarifying questions. Brand defaults + 1-tap correction + household invite after 3rd item.
   - [x] Brand default logic (global popularity) — `getGlobalBrandDefault()` in db.go, auto-assigns when ≥2 picks & ≥40% share
   - [x] 1-tap brand correction UI with confirmation — PennyBar shows "I picked [Brand]" + OK/Change for auto-assigned
   - [x] Household invite prompt after item #3 (not time-based) — changed from loginCount===2 to items≥3
   - [x] A/B test: `onboarding_v2` test seeded, control vs brand_defaults, tracks items_added_day1 + brand confirmations/corrections
   - [x] Dietary attribute matching in brand defaults (Phase 2) — `getDietaryBrandDefault()` queries brand_choices from users with matching dietary profiles, falls back to global popularity
   - **Owner:** Product + AI
   - **Timeline:** 2 weeks
   - **Blocks:** All other features

2. **11-Star Moment Narrative Lock** — "You never ask 'Did you get milk?' again." Every feature roadmap decision must ladder to household coordination + relief, not convenience or feature accumulation.
   - [x] Brief entire team on narrative — see `11_STAR_NARRATIVE.md`
   - [ ] Update pitch deck + website hero (CEO action: pick from 3 messaging options in narrative doc)
   - [x] Roadmap review: remove/defer features that don't pass Gate 2 — documented in narrative doc
   - **Owner:** CEO + Marketing
   - **Timeline:** 1 week

#### P1 — Ship After Core Gates Validated (Next 30 Days)

3. **Data Flywheel Documentation** — Chart the compounding story: Month 0-3 (basic history) → Month 3-6 (brand memory) → Month 6-9 (household patterns) → Month 9-12 (cross-household trends). Document KPIs per stage.
   - [x] Write 12-month data compounding narrative — see `DATA_FLYWHEEL.md`
   - [x] Define retention/activation targets per stage — Day 1: 60%, Day 7: 50%, Day 30: 35%, Household: 25%
   - [x] Update CLAUDE.md with data flywheel rules — Gate 3 section updated with references + rules
   - **Status:** Done
   - **Owner:** Product + Data

4. **Design Drift Fixes** — Brand consistency audit + fixes.
   - [x] Replace #2E7D32 with #35644F throughout app (consumer app already correct; #2E7D32 is only in brand portal by design)
   - [x] Remove Roboto font; confirm Avenir/Avenir Next only (removed from MilestoneCard, WrappedCard, brand digest email)
   - [ ] QA on iOS + Android
   - **Owner:** Design + Frontend
   - **Timeline:** 3 days

#### P1 — Ship After Core Gates Validated (cont.)

7. **F1: UX Friction Audit — Fewer Taps, More Automatic** — P1, Size M
   - [x] Auto-submit: auto-sends simple grocery items (1-4 words) 3s after the last keystroke (each keystroke restarts the wait; no trailing space needed, so dictation works), only while the caret is at the end with nothing selected; circular progress ring on send button (was 1.5s; FIX_LIST row 43, 2026-12-13)
   - [x] Swipe-to-check: right-swipe on list items toggles checked state (60px threshold, green reveal)
   - [x] Commodity fast-track: 29 common items skip brand disambiguation entirely when auto-assigned
   - [x] Auto-confirm timer reduced from 8s to 4s for non-commodity auto-assigned brands
   - Source: User feedback F1 (2026-03-08)
   - Gates: Passes G1 (faster first-5-minutes), G2 (less friction = more household trust), G3 (tap data improves Penny's UX model)
   - **Status:** Done
   - **Owner:** Product + Frontend

9. **Saved List Sharing via Link** — Share saved lists via a public link using the fork/copy model (not live-linked). Extend `shared_links` table with nullable `saved_list_id`. Unauthenticated recipients can view the list using existing shared-list infrastructure. Authenticated recipients get two actions: "Add to My List" (merge items into active list with summary: "Added 8 items, 4 already on list") and "Save as My List" (create a personal copy). Brand fidelity must be preserved in shared copies — dietary needs depend on accurate brand info.
   - Passes Gate 1 (sharing is zero-friction — just a link), Gate 2 (household coordination — "here's what we always buy at Costco"), Gate 3 (shared list data reveals cross-household brand preferences).
   - Files: `db.go`, `handlers_settings.go`, `SharedListScreen.tsx`, `SavedListsScreen.tsx`
   - **Owner:** Product + Backend + Frontend
   - **Timeline:** 1 week

### Phase 1 — Penny Swaps MVP + Sharing Fixes (Weeks 1-2)

> **North star:** Get 5 swaps accepted by real users. Prove the unit economics.

#### M1. Penny Swaps v0 — Consumer Experience
**Size:** L (2 weeks)
**Priority:** P0 — Revenue blocker
**Status:** Done

**Description:**
When a user's grocery list contains an item that matches an active brand deal, Penny suggests a swap conversationally. "Hey, I see you have Heinz ketchup — want to try Sir Kensington's? You'd save $1.50." The swap appears inline in the list as a dismissible card below the original item. User taps "Swap" or "No thanks." Penny remembers preferences — if you decline a brand 3 times, she stops suggesting it.

**CX Insight:** Swaps must feel like a helpful friend's recommendation, not an ad. The moment it feels like sponsored content, trust in Penny collapses. Framing matters: "save money" not "try this brand." Penny's enthusiasm level MUST be identical for sponsored and organic suggestions — shoppers detect promotional voice patterns instantly.

**UX Notes (validated by 6-person shopper focus group March 2026):**
- Swap card appears directly below the matched item in the list. No notifications, no modals, no full-screen takeovers (6/6 consensus on inline placement).
- Shows: brand logo, product name, unit-normalized price comparison (per oz/per unit, NOT just raw savings), "Swap" and "No thanks" buttons, "Why?" button with REAL data (ingredient comparison, ratings — NOT marketing copy), "Brand Partner" disclosure label (always visible on paid swaps).
- The "Why?" button is essential but MUST surface real data. An empty "Why?" backed by marketing copy is worse than no "Why?" button — it confirms "just an ad" and destroys trust (Sarah, Marcus, Priya all flagged this independently).
- Card disappears on dismiss with a gentle animation.
- "Pre-trip swap preview" mode: consolidated "Penny's Picks" review before shopping begins. Shoppers prefer making swap decisions in planning mode, not execution mode (James).
- Optional "decline reason" when tapping "No thanks" — feeds back into Penny's learning ("tried it before", "dietary restriction", "brand loyal"). Users want to feel they're teaching, not just dismissing (Devon).

**Shopper Anti-Patterns (will cause app deletion):**
1. **Bait-and-switch pricing:** Savings figure must be accurate at user's actual store — national average pricing is unacceptable (Linda: deal-breaker)
2. **Allergen-blind suggestions:** Swaps that conflict with recorded dietary restrictions are a SAFETY issue — must be hard-filtered at system level, not soft-warned (Priya: deal-breaker)
3. **Mid-trip interruptions:** No swap suggestions after user starts shopping trip — execution mode is sacred (James, Sarah, Linda)
4. **Missed savings shaming:** NEVER show declined swaps as "missed savings" — deliberate choices are not failures (Priya)

**Architect Notes:**
- New tables: `brand_deals`, `swap_events`, `swap_suppressions` (see TECH_DESIGN_PENNY_SWAPS.md for full schema)
- Matching logic: after Penny processes a list addition, check `brand_deals` for active deals where `competitor_product` fuzzy-matches the added item. Personalize the "why" message based on user's value axis (price for budget shoppers, ingredients for health-conscious).
- Penny's system prompt gets swap awareness: when a match exists, she weaves the suggestion into her response naturally
- Frequency cap: default 2-3 per session (user-configurable), unlimited mode for power users
- Decline tracking: **3 declines = permanent suppression** (6/6 shopper consensus, non-negotiable)
- Allergen hard filter: swap suggestions MUST NOT conflict with user's dietary profile
- Cooldown: min 42 days between repeat swaps for same user/brand (brand PM consensus on cooling period)

**Staff Dev Notes:** Fuzzy matching is the hard part. Start with exact UPC/product name match from a curated list. Don't try to match "ketchup" to every ketchup brand — match "Heinz Ketchup 20oz" to the specific deal. Andy seeds the first 10 deals manually via admin dashboard.

**Acceptance Criteria:** ✅ All met
- [x] Active deal matches trigger a swap suggestion in Penny's response
- [x] Swap card renders below the matched item with brand logo, product, unit price comparison, savings
- [x] "Swap" replaces the item on the list and logs `swap_events` with action=accepted
- [x] "No thanks" dismisses the card, logs action=declined, optionally captures decline reason
- [x] "Why?" button shows real data (ingredients, unit price, ratings) — never marketing copy
- [x] "Brand Partner" disclosure label visible on every paid swap card (now "Sponsored · {Brand}" with "Why this?", FIX_LIST 13)
- [x] Max 3 pending swap suggestions (frequency cap in `checkDealsForItems`, resets on accept/decline)
- [x] 3 declines for same deal = permanent suppression
- [x] Allergen/dietary conflicts are hard-filtered (never shown)
- [x] Budget decremented on acceptance; campaign pauses at cap (hard stop, not soft)
- [x] Admin can create/edit/deactivate deals via `/admin`

**v1 Stretch Goals (merge when brand portal ships product descriptions):**
- ✅ Extend `brand_deals` with: `product_description`, `key_benefits` (JSON array), `brand_story` (text) — all 3 columns added, brand portal accepts them on deal creation, swap card returns them with graceful degradation (omitempty)
- Penny explains WHY the swap is good conversationally, not just via card
- User can ask follow-up questions about the swapped product
- ✅ Track conversational depth per swap — `conversation_depth` column on `swap_events`
- Commodity items: lean on savings; premium items: lean on product qualities

---

#### M2. Fix Sharing & Invite Flow
**Size:** M (1 week, parallel with M1)
**Priority:** P0 — Sharing is the distribution channel for swaps
**Status:** Done

**Description:**
Sharing is the primary distribution mechanism. Fix the known bugs and add attribution tracking so we can measure the viral loop that makes swaps valuable to brands.

**CX Insight:** Every broken invite link is a lost household. Households are the atomic unit of grocery shopping — if sharing doesn't work flawlessly, the app is a single-player notepad competing with Apple Notes.

**UX Notes:** Share button should use the native Web Share API where available, falling back to copy-link. The invite link should show a branded preview card when pasted in iMessage/WhatsApp (Open Graph tags). After joining, both users should see a confirmation in Penny's chat.

**Architect Notes:**
- Fix: invite links that 404 or redirect incorrectly
- Fix: wrong/missing brand logos on shared lists
- Add: `referral_source` tracking on user creation (which invite link, which user)
- Add: Open Graph meta tags on invite URLs for rich previews
- Add: Penny notification to inviter when someone joins their household

**Staff Dev Notes:** Editable list names already exist in saved lists — surface the rename option on the main list view. The SMS notification on join uses existing Twilio infrastructure.

**Acceptance Criteria:**
- Invite links work on all tested browsers (Chrome, Safari, Firefox mobile)
- Joining a household sends SMS/push to the inviter
- Penny acknowledges the new household member in chat
- Invite links show branded preview cards in iMessage/WhatsApp
- Referral attribution tracks which user invited which
- Brand logos render correctly on shared lists
- List name is editable (tap to rename, e.g. "Tim and Wendy's List")

---

#### M3. Swap Admin Tooling (Seed Deals)
**Size:** S (3-4 days, parallel with M1)
**Priority:** P0 — Enables M1
**Status:** Done

**Description:**
Extend the existing admin dashboard so Andy can manually create and manage brand deals. This is the "database seed script" from the CEO synthesis — no brand portal needed yet, just admin CRUD.

**Architect Notes:**
- Add admin routes: `POST /admin/deals`, `PUT /admin/deals/:id`, `DELETE /admin/deals/:id`, `GET /admin/deals`
- Deal fields: brand name, brand logo URL, competitor product (text), offer product (text), discount amount (cents), daily budget (cents), status (active/paused/expired), start/end dates
- Add deal performance view: impressions, acceptances, declines, acceptance rate, spend-to-date

**Acceptance Criteria:**
- Admin can create a deal with all required fields
- Admin can pause/resume/delete deals
- Admin sees deal performance metrics (offered, accepted, declined, acceptance rate)
- Admin can set and see budget remaining
- Deals with $0 budget remaining auto-pause

---

### Phase 2 — Brand Portal + Payment (Weeks 3-4)

> **North star:** First brand pays with a credit card. Revenue = real.

#### M4. Brand Portal v0 (brands.thrift.ly)
**Size:** L (2 weeks)
**Priority:** P0 — Revenue infrastructure
**Status:** Done

**Description:**
A separate web app at `brands.thrift.ly` where brand product managers can sign up, create deals, set budgets, and see performance. This is the self-serve experience that 14/18 focus group participants said they'd use without a sales call.

**UX Notes:**
- Landing page: "Put your product on every grocery list. $1.50 per swap." Clear value prop, no jargon.
- Sign-up: corporate email only (validate domain against a CPG company list + catch-all validation). "Request Demo" link for enterprise.
- Dashboard: single-page view with (1) active deals, (2) create new deal form, (3) performance chart (swaps over time), (4) spend tracker, (5) **Competitive Swap Intel** panel.
- **Competitive Swap Intel** (the killer feature from focus groups): "In the [Ketchup] category, [Heinz] was swapped out 47 times this week. Top replacements: Sir Kensington's (23), Primal Kitchen (14), Other (10)." This is anonymized, aggregated data — no PII. This view is visible to ALL brands in the category, even those without active deals. It's the FOMO engine.
- Design: clean, professional, minimal. Think Linear or Stripe dashboard, not enterprise software.

**Architect Notes:**
- Separate frontend (React app) served from `brands.thrift.ly` subdomain. Same Go backend, new route prefix `/brand/`.
- New tables: `brand_users` (id, email, company_name, verified, created_at), `brand_sessions` (same pattern as user sessions)
- Corporate email validation: check domain against a curated list of known CPG domains + MX record validation. Manual approval queue for unknown domains.
- Auth flow: email + password, email verification link, no phone/SMS needed.
- API routes: `POST /brand/register`, `POST /brand/login`, `GET /brand/dashboard`, `POST /brand/deals`, `GET /brand/deals`, `GET /brand/category-intel/:category`

**Staff Dev Notes:** The brand portal is a second React app — do NOT bolt it onto the consumer App.tsx. Separate Vite config, separate entry point. Shares the Go backend. Deploy as a separate Railway service or as a subdomain route on the same service.

**Acceptance Criteria:**
- Brand manager can register with corporate email and receive verification
- Non-CPG email domains are rejected with "Contact us for access"
- Brand manager can create a deal (pick category, competitor product, their product, discount, budget)
- Dashboard shows: active deals, total swaps, acceptance rate, spend, budget remaining
- Competitive Swap Intel panel shows anonymized category swap data
- "Founding Brand" badge for first 10 brands

---

#### M5. Stripe Payment Integration
**Size:** M (1 week)
**Priority:** P0 — Proof of willingness to pay
**Status:** Done

**Description:**
Brand managers add a credit card and fund their deal budget. Charges are per-swap (post-pay) or pre-funded (deposit). Start with pre-funded deposits for simplicity — brand deposits $100, swaps deduct from balance.

**Architect Notes:**
- Stripe Checkout for initial deposit. Stripe Customer + PaymentMethod stored in `brand_users`.
- New table: `brand_balance` (brand_user_id, balance_cents, last_deposit_at). Deducted on each accepted swap.
- Webhook: `payment_intent.succeeded` credits the brand balance.
- Low-balance email alert at 20% remaining. Auto-pause deals at $0.
- Future: move to per-swap billing (Stripe Usage Records) when volume justifies it.

**Staff Dev Notes:** Use Stripe Checkout Sessions — do NOT build a custom payment form. Redirect to Stripe, handle the webhook. Keeps us out of PCI scope.

**Acceptance Criteria:**
- Brand manager can deposit funds via Stripe Checkout ($50 minimum)
- Balance displays on dashboard, updates in near-real-time after swaps
- Deals auto-pause when balance hits $0
- Low-balance email at 20% remaining
- Stripe webhook processes deposits reliably (idempotent)
- Brand can view transaction history (deposits, swap charges)

---

### Phase 3 — Receipt Insights + Dashboard + Scale (Weeks 5-8)

> **North star:** $500/mo in swap revenue. 10+ paying brands. Receipt-verified purchase attribution.

#### M7. Receipt Reading for Purchase Verification
**Size:** L (2-3 weeks)
**Priority:** P1 — Closes the attribution loop for brands
**Status:** Done — backend (handlers_receipt.go, penny.go) + frontend (ReceiptScreen.tsx with list/detail views, confidence badges, user confirmation flow, swap verification)

**Description:**
Users photograph their grocery receipt after shopping. Penny reads it via a two-stage pipeline (AWS Textract for OCR + Claude for entity resolution), confirms which swapped items were actually purchased, and awards applicable savings. For brands, this closes the attribution loop: "47 swaps offered, 31 accepted, 22 confirmed purchased via receipt." Brands pay a premium ($2.50 vs $1.50) for receipt-verified purchases.

**CX Insight (validated by 6-person shopper + 6-person specialist focus groups):**
- Receipt scanning adoption is bimodal: ~50% enthusiastic (Linda 8/10, Devon 9/10), ~30% prefer digital alternatives (Marcus 3/10, James 4/10 — want email receipt / loyalty app integration). Build both paths.
- Receipt scanning must be OPTIONAL for savings tracking but REQUIRED for premium verified payouts.
- Blurry/partial receipt handling is a UX quality gate: if the first failure is punishing, the feature is abandoned. Accept partial reads gracefully.
- Privacy is a real concern: grocery receipts reveal health conditions, religious practices, financial stress. Specific privacy policy required (not vague "we take your privacy seriously").

**UX Notes:**
- Primary: in-app guided capture with quality gating (contrast/focus threshold, like bank check deposit). Secondary: camera roll upload as fallback (flagged lower trust for fraud scoring).
- Long receipts (Costco): multi-photo with server-side stitching for MVP; scroll capture Phase 2.
- Digital receipts: email forwarding to penny@thrift.ly → parse HTML/JSON (Instacart, Walmart, Target email receipts are structured data with 100% fidelity — Phase 1 priority).
- Loading state: "Penny is reading your receipt..." with typewriter personality (30-60s acceptable with good feedback).
- Partial reads: "I found 3 of 5 items — want to confirm the rest?" NOT "Failed, retake photo."
- User confirmation flow for low-confidence matches: "Is SKEN KETCH 20OZ the Sir Kensington's Ketchup?" → yes/no → feeds abbreviation database.

**Architect Notes (validated by 6-person specialist focus group):**
- **Two-stage pipeline:** AWS Textract Expense Analysis for structured extraction (store, date, line items, totals, UPCs) → Claude for entity resolution and item matching. Textract purpose-built for receipts; Claude for reasoning about abbreviations.
- Image upload endpoint: `POST /api/receipt` (multipart form data)
- At upload: assign UUID, compute SHA-256 hash, store original unmodified image, perceptual hash for dedup, write to append-only audit log. ALL before processing.
- Extraction fields: store_name, store_address, transaction_date, line_items [{raw_text, price, qty, upc_if_present}], subtotal, tax, total, payment_method_type.
- Math validation: line items sum ≈ subtotal + tax ≈ total (failure → flag for review).
- Item matching: (1) UPC lookup (highest confidence), (2) deterministic abbreviation DB with retailer-specific patterns, (3) Claude LLM for unmatched long-tail. Log resolution_method for auditability.
- User confirmations feed back into `retailer_abbreviations` table — this is the flywheel that makes matching improve over time.
- New tables: `receipts`, `receipt_line_items`, `receipt_hashes`, `swap_claims`, `claim_audit_log`, `retailer_abbreviations` (see TECH_DESIGN_PENNY_SWAPS.md for full schema)
- Evidence retention: 2 years active, 5 years cold storage = 7 years total. SHA-256 chain of custody. Original image required.
- **Thriftly = trusted intermediary:** Brands NEVER see receipt images. Only aggregated verification results. This is a competitive moat AND privacy protection.

**Fraud Prevention (see TECH_DESIGN_PENNY_SWAPS.md for full checklist):**
- Tier 1 (at upload): perceptual hash dedup, rate limiting (3/day, 10/week), date consistency, new account gate
- Tier 2 (async): math validation, Error Level Analysis, price plausibility
- Tier 3 (batch): device fingerprint clustering, cross-user dedup, buy-return defense (30-day payout hold)
- Published fraud rate in brand dashboard — transparency builds trust

**Staff Dev Notes:** Two-stage pipeline (Textract + Claude) is the specialist consensus. Claude Vision alone is excellent at reasoning but not optimized for structured receipt extraction. Textract's expense model outperforms on raw OCR; Claude's strength is "SKEN KETCH 20OZ" → "Sir Kensington's Ketchup" reasoning. Play to each tool's strengths.

**Accuracy Targets:**
- Store/date/total: >97%
- Line items extracted: >90%
- Item-to-product matching (lookup DB): >85%
- Item-to-product matching (LLM fallback): >75%
- End-to-end auto-verify rate: >70% (without user confirmation)
- Fraud false positive rate: <2%

**Acceptance Criteria:**
- User can photograph a receipt from the chat interface (guided capture + camera roll)
- Two-stage OCR pipeline extracts line items with >90% accuracy on major retailer receipts
- Perceptual hash dedup prevents receipt reuse
- Partial reads show what was found and offer user confirmation for low-confidence items
- User confirmations feed back into abbreviation database
- Purchased swap items marked as verified in `swap_events`
- Brand dashboard shows verified purchase count alongside swap acceptance count
- Receipt images stored with SHA-256 hash, 7-year retention policy
- 30-day payout hold on all verified claims (buy-return defense)
- Fraud rate published in brand dashboard

---

#### M9. Brand Dashboard v2 — Full Reporting
**Size:** M (1-2 weeks)
**Priority:** P1 — Justifies continued brand spend
**Status:** Done

**Description:**
Upgrade the brand dashboard with the reporting metrics that 16/18 focus group participants said they need. This is what turns a pilot into recurring spend.

**UX Notes:** Dashboard sections:
1. **Campaign Overview** — active deals, total spend, swaps, acceptance rate, CPA vs industry benchmarks
2. **Competitive Intel** — category swap trends, competitor swap-out volume, your brand's share of swaps
3. **Purchase Verification** — receipt-confirmed purchases, conversion funnel (offered → accepted → purchased)
4. **Trend Charts** — swaps/day over time, acceptance rate over time, spend over time
5. **Export** — CSV download for all data, email digest (weekly summary)

**Architect Notes:**
- All metrics computed from existing tables: `swap_events`, `brand_deals`, `receipts`
- Add materialized views or cached aggregations for dashboard performance (don't compute on every page load)
- Weekly email digest: cron job sends HTML email with key metrics to brand users (via SendGrid)
- CSV export: server-side generation, signed download URL

**Acceptance Criteria:** ✅ All met
- [x] Dashboard loads in <2s with up to 10K swap events
- [x] Competitive Intel shows category-level swap data (anonymized) — `handleCategoryIntel`, `handleCompetitiveIntel`
- [x] Purchase verification funnel shows offered → accepted → purchased — `verified_purchases`, `pending_claims`, `purchase_rate`
- [x] Weekly email digest sent every Monday with prior week's metrics — `sendPendingBrandDigests()`
- [x] CSV export works for all data views — `handleBrandExport`
- [x] Brand manager can set date range filters on all charts — `?days=` param on brand dashboard

---

### Previous Roadmap Items (Still Valid — Marketplace Takes Priority)

> These items remain important for product quality and retention. They will be worked on as bandwidth allows, interleaved with marketplace phases. Priority numbers are relative within this section.

#### R1. Conversational Onboarding via Penny
**Size:** L (2-3 weeks)
**Priority:** P1 — Activation gate for swaps (users need items on list for swaps to fire)
**Status:** Done (4-session progressive onboarding: greeting, name, sharing, SMS, swaps)

**Description:**
New users currently land on an empty list with no guidance beyond Penny's greeting. Onboarding should happen naturally through conversation with Penny — she introduces herself, asks what the user is shopping for, offers to create their first list, and teaches key features (sharing, SMS, saved lists) organically as the user engages.

**CX Insight:** First-session drop-off is the biggest risk for a new app. Users who don't add 3+ items in their first session are unlikely to return. Penny should make the first interaction feel like chatting with a helpful friend, not figuring out an app.

**UX Notes:** No tutorial screens or modals. The onboarding IS the product — Penny chats, user responds, items appear. Progressive disclosure of features (sharing, trips, SMS) happens over the first few sessions, not all at once. **Updated:** Onboarding should now also introduce swaps naturally — "I can help you find deals too!"

**Architect Notes:** Requires tracking onboarding state per user (e.g. `onboarding_step` column or a flags set). Penny's system prompt needs onboarding-aware logic — detect new/empty-list users and shift personality to welcoming mode.

**Acceptance Criteria:**
- New user sees Penny greeting within 1s of first login
- Penny asks an open-ended question ("What do you need from the store?")
- First items are added through conversation
- Sharing/SMS features introduced in session 2-3, not session 1
- Swaps introduced naturally after first list has 3+ items
- No modals, tooltips, or tutorial overlays

---

#### R3. Full "Done Shopping" Flow
**Size:** M (1-2 weeks)
**Priority:** P2 — Retention driver + receipt scanning trigger
**Status:** Done (trip duration, save list, receipt scan, confetti, clear items)

**Description:**
Currently the "Done" button just ends the trip. A complete post-shopping experience should include: trip summary (items checked off, time spent), Penny congratulating the user, option to save the list for next time, and clearing checked items. **Updated:** This is also the natural trigger for receipt scanning (M7) — "Nice trip! Snap a photo of your receipt and I'll track your savings."

**CX Insight:** The end-of-trip moment is a natural engagement peak — users feel accomplished. Celebrating that moment drives habit formation. "You got 14 items in 23 minutes!" feels good.

**UX Notes:** Full-screen summary card with Penny's personality. Confetti for first trip. Option to "Save this list" for reuse. Auto-clear checked items after confirmation. Receipt scan prompt after summary.

**Architect Notes:** Requires storing trip start time (already have it), calculating duration, counting items checked during the trip window. The saved-list flow already exists — just needs a trigger point.

**Acceptance Criteria:**
- Tapping "Done" shows a summary screen with item count and trip duration
- Penny says something encouraging and personalized
- "Save this list" option creates a saved list from the trip's items
- Checked items are cleared after user confirms
- First-ever trip completion shows confetti
- "Scan your receipt" prompt appears after summary (when M7 is built)

---

#### R4. Server-Sent Events for Real-Time List Updates
**Size:** L (2-3 weeks)
**Priority:** P3 — Scale optimization
**Status:** Planned — not urgent until >100 DAU

**Description:**
Replace the current polling model (frontend fetches `GET /api/list` every few seconds) with SSE. When any household member modifies the list, push the delta to all connected members instantly.

**Architect Notes:** Add `GET /api/list/events` endpoint that holds an SSE connection. On any list mutation (add, remove, toggle, claim), broadcast to all connected household members. This eliminates 80-90% of server requests and gives sub-second sync. Works through Cloudflare and Railway's proxy. No websocket complexity needed.

**DevOps Notes:** SSE connections are long-lived — need to monitor connection counts and set reasonable timeouts (30s heartbeat, 5min max before reconnect). Railway's proxy timeout may need adjustment.

**BI Notes:** Track: polling requests/min before vs SSE connections after. Measure: server CPU reduction, bandwidth reduction, time-to-sync for household changes.

**Acceptance Criteria:**
- List updates appear on other household members' screens within 1s
- No polling requests when SSE is connected
- Graceful fallback to polling if SSE connection fails
- Server handles 100+ concurrent SSE connections without issues

**As built (2026-12-02):** the stream is `GET /api/list/stream`. The client (`useListStream`) reconnects: it leaves the browser's own retry alone while the stream is CONNECTING, and once it is CLOSED opens a new stream after 1 s, doubling to 30 s, one attempt at a time; after an error it reloads the list to catch up. There is no polling fallback; an old code comment that described one described something that never existed.

---

#### R5. End-to-End Tests (Playwright)
**Size:** M (1-2 weeks)
**Priority:** P1 — Shipping brand portal + payments without E2E coverage is a reliability risk
**Status:** Done — 88 E2E tests across 10 spec files, all passing (auth, list, navigation, penny, profile, swaps, API, assets, help, auth-linking)

**Description:**
Playwright E2E tests covering critical user flows: login, add items, check items, share with household, trip planning. The config and directory structure (`frontend/e2e/`, `playwright.config.ts`) already exist. **Updated:** Add swap acceptance flow and brand portal login to the critical path tests.

**Staff Dev Notes:** Start with 5 critical-path tests, not comprehensive coverage. The 80/20 is: (1) phone login → add item → see it on list, (2) email register → login, (3) household invite → join → shared list, (4) Penny chat → items added, (5) trip plan → done shopping. Add (6) swap offered → accepted and (7) brand portal login → create deal when marketplace ships.

**DevOps Notes:** Run Playwright in CI on every PR. Use `--project=chromium` only (skip webkit/firefox) to keep CI fast. Consider running full browser matrix only on main branch merges.

**BI Notes:** Track: test suite duration, flakiness rate, bugs caught by E2E vs found in production.

**Acceptance Criteria:**
- 5-7 critical-path E2E tests pass in CI
- Tests run in <3 minutes
- Tests use mock Twilio/Claude (no real API calls)
- CI blocks merge on E2E failure
- Flakiness rate <5% over 30 days

---

### From Quick Wins

- **Error monitoring (Sentry)** — Sentry integration for Go backend + frontend. Error alerting on production crashes. Required before Stripe webhooks go live.
- **Expand Go test coverage to replace manual UAT** — Add integration-style tests that exercise full request flows (multi-step auth → list CRUD → sharing → swaps → receipts) as Go tests, so UAT runs automatically via `go test` with no manual approval. Target: every endpoint has happy path + 3 edge case tests minimum. Priority areas: email webhook parsing, SMS webhook parsing, receipt photo flow, brand resolve, household cross-user scenarios.

### From Learning Loops

#### Architecture Overview

| Level | Learning Unit | Core Question | Status |
|-------|--------------|---------------|--------|
| **1. Individual** | Single user | "What does THIS person want?" | **In Progress** — signals, learnings, batch processing shipped |
| **2. Household** | Shared group | "How does this household coordinate?" | **In Progress** — coordination score in processLearnings |
| **3. Brand** | Advertiser | "What makes a swap succeed?" | **In Progress** — brand performance metrics in processLearnings |
| **4. Location** | Store/region | "What's available and at what price WHERE?" | Planned — requires receipt data at scale |
| **5. Business** | Platform | "What makes the marketplace healthy?" | **In Progress** — business_metrics_daily |

#### Foundation (Shipped)

- [x] `user_signals` table — captures behavioral events (swap accept/decline, item adds)
- [x] `penny_learnings` table — scope-based knowledge store with confidence scores
- [x] `store_prices` table — crowdsourced price data from receipts
- [x] `recordSignal()` — async signal capture on swap and list events
- [x] `processLearnings()` — 6-hour batch: shopping frequency, price sensitivity, preferred day, household coordination, brand performance, store price levels
- [x] `GET /api/penny/insights` — returns accumulated learnings
- [x] Collect-then-write pattern for SQLite safety

#### L1: Individual Learning (Current Sprint)

- [x] Shopping frequency pattern (daily/frequent/weekly/occasional)
- [x] Price sensitivity from swap behavior (high/moderate/low)
- [x] Preferred shopping day (most active day)
- [x] **Dietary profile** — user_dietary_profiles table, GET/PATCH /api/preferences, allergen hard-filter on swaps
- [x] **Penny context enrichment** — inject learned preferences into Penny's Claude system prompt
- [x] **Preference reset** — DELETE /api/preferences/reset (right to forget)
- [x] **Structured decline reasons** — decline_reason column on swap_events, captured on decline
- [x] **Repurchase cycle detection** — "You buy milk every 7 days" from list + modification patterns
- [x] **"Penny Knows" insights card** — shows learned preferences in Penny settings, with close button

#### L2: Household Learning

- [x] Household coordination score (high/medium/low)
- [x] Active member tracking
- [x] **Household dietary union** — merged allergens across all members, GET /api/household/dietary
- [x] **Duplicate purchase prevention** — alert when 2 members add same item within 4 hours
- [x] **Repurchase nudge** — GET /api/penny/nudges returns items due for restock based on cycle detection
- [x] **Shopping role detection** — classifies household members as primary_shopper/list_builder/occasional

#### L3: Brand Learning

- [x] Brand accept rate tracking
- [x] Brand performance classification (strong/average/weak)
- [x] **Deal performance daily** — daily aggregation of impressions/accepts/declines per deal
- [x] **Segment analysis** — processSegmentAnalysis() + GET /api/admin/segment-analysis
- [x] **Category-level insights** — GET /api/admin/category-insights with top decline reasons per category
- [x] **"Optimize This Deal" recommendations** — GET /brand/optimize/{id} rule-based actionable recommendations
- [x] **Brand portal deep dive UI** — BrandDealDeepDive component with performance chart, decline reasons, optimization recommendations

#### L5: Business Learning

- [x] **Daily business metrics snapshot** — DAU/WAU/MAU, swap funnel, revenue, brand health
- [x] **Cohort retention analysis** — weekly cohorts, GET /api/admin/cohort-analysis
- [x] **Churn prediction signals** — days_inactive, decline_streak, swap_fatigue, list_abandonment
- [x] **Marketplace health index** — daily supply/demand/balance/concentration scoring, GET /api/admin/marketplace-health
- [x] **Enhanced admin dashboard** — business metrics sparkline, churn risk list, cohort retention table, marketplace health display

### From CEO Panel Strategic Recommendations

#### Tier 1: Quick Wins (immediate revenue impact)

- [x] **Swap interaction enrichment** — `time_to_action_ms`, `why_tapped` on swap_events
- [x] **Category taxonomy** — 92 grocery categories across 14 parent groups, auto-categorization, `GET /api/categories`
- [x] **Household savings visibility** — `swap_savings_cents` on list_items, green badge in frontend

#### Tier 2: Medium-term bets (significant revenue within 90 days)

- [x] **Competitive Swap Intel panel** — `GET /brand/competitive-intel` with per-deal acceptance rate, category rank, competing deals, category summary
- [x] **User preference predictor** — per-user acceptance rate by category+brand, confidence-weighted blending, auto-suppression of low-probability swaps
- [x] **Organic swap propagation tracking** — `swap_propagations` table, daily detection of household brand adoption, admin endpoint
- [x] **Store data schema** — `stores` + `store_prices` tables, search/filter API, admin stats, linked to receipts + trips

#### Tier 3: Long-term moats (transformative revenue within 12 months)

- [x] **Category intelligence subscriptions** — `GET /brand/category-report/{category}` with free/premium tier gating, brand_subscriptions table
- [x] **Predictive category alerts** — rising star, declining brand, and category heating detection via `processCategoryAlerts()`, dual admin/brand access
- [x] **Dynamic auction pricing** — brands bid for swap slots when competing in same category ✅ done: bid score = discount × predicted acceptance, highest wins, losers logged as 'outbid'

### From Buy-vs-Build

#### BUY NOW — Replace with off-the-shelf

| Area | Current State | Replace With | Effort | Saves | Cost |
|------|--------------|-------------|--------|-------|------|
| ~~**Error monitoring**~~ | ~~log.Printf() only~~ | **Sentry** ✅ Done | — | — | $0 |
| ~~**Internal analytics**~~ | ~~custom SQL~~ | **PostHog** ✅ Done | — | — | $0 |
| ~~**Real-time sync (R4)**~~ | ~~Polling~~ | **SSE (built-in)** ✅ Done | — | — | $0 |
| **Auth system** | ~500 LOC custom (4 auth methods) | **Clerk** free tier (10K MAU) | 3-5 days | Auth maintenance burden | $0 |

### R6. Codebase Refactor

> **Goal:** Improve maintainability, reduce cognitive load, and prepare the codebase for scale — without changing any user-facing behavior or API contracts.

#### Backend Refactor
- [x] **Split monolithic Go files** — Extracted `handlers_logo.go` (logo proxy, cache, placeholder, brands) and `handlers_swap.go` (deal matching, auction) from `handlers_list.go` (2216→1597 lines). ✅ Done
- [x] **Extract middleware** — Already composable: `requireSession()`, `requireAdmin()` (auth gating), `checkRateLimit()`, `checkRateLimitBucket()` (rate limiting), panic recovery + Sentry + security headers (top-level wrapper in server.go). ✅ Already done
- [x] **Introduce request/response types** — Extracted 22 anonymous structs into named types in `models.go` (GoogleAuthRequest, EmailLoginRequest, ParseAndAddRequest, ListEditRequest, BrandResolveRequest, FeedbackSubmitRequest, SavedListCreateRequest, etc.) ✅ Done
- [x] **Database query consolidation** — Extracted `getUserHouseholdID()` helper (8 inline queries → 1 helper). Consolidated swap event triple-COUNT patterns into single queries with CASE WHEN across handlers_brand.go, handlers_admin.go, handlers_metrics.go, handlers_learning.go. Replaced N+1 deal stats query in getBrandDeals with batched GROUP BY. ✅ Done
- [x] **Error handling consistency** — Standardize error responses. ✅ Done: all production handlers use `writeJSON()`. Only 2 acceptable `http.Error` calls remain (HTML 404 in serveWithOGTags, panic recovery middleware).

#### Frontend Refactor
- [x] **Extract screens** — 15 screens extracted into separate component files (Phone, Code, Email*, Profile, Help, Share, Admin, Penny, Earnings, Receipts, SharedList, etc.). Home screen remains in App.tsx due to heavy state coupling.
- [x] **Code splitting** — 12 screens lazy-loaded via React.lazy for faster initial load (740→486KB main bundle).
- [x] **Extract inline styles** — Shared style utilities (`layout`, `buttons`, `text`, `containers`) added to `styles.ts`. Applied across 14 components (App.tsx, ItemRow, PennyBar, ReviewSheet, SwapCard, ItemEditSheet, NavigationMenu, DoneSummaryModal, PostSwapShareCard, EarningsScreen, ConfirmModal, JoinPrompt, auth screens, FeedbackWidget, WrappedCard). ✅ Done
- [x] **State management (partial)** — Extracted `useToast`, `useConfirmModal`, `useKeyboardOpen` hooks into `hooks/` directory. Remaining: `useAuth`, `useList`, `useSwaps` (deeply coupled, diminishing returns).
- [x] **API layer** — Extracted `fetchAPI`, `fetchAction`, `postJSON`, `patchJSON` into `api.ts` with generic types and configurable session expiry handler. Eliminated fetchAPI prop drilling from 9 components.
- [x] **Component library** — Shared UI primitives extracted: StatusBadge (5 semantic variants + bordered mode), SectionHeader, plus `buttons.primary`/`buttons.destructive`/`buttons.icon`/`buttons.pill` style objects in styles.ts for consistent button styling. ✅ Done

#### Testing Refactor
- [x] **Test helpers** — Already well-organized: `loginUser()` (521 uses), `createListItem()`, `doRequest()`, `parseJSON()`, `getSessionCookie()`, `doSMSRequest()`, `doEmailRequest()`, `createTestDeal()`, `setupEarningsTestData()`. ✅ Already good.
- [x] **Test organization** — Split `main_test.go` (22K lines, 943 tests) into 12 domain-specific files: `auth_test.go`, `list_test.go`, `swap_test.go`, `receipt_test.go`, `saved_lists_test.go`, `settings_test.go`, `penny_test.go`, `brand_portal_test.go`, `admin_test.go`, `webhook_test.go`, `test_helpers_test.go`. ✅ Done

#### Priority & Timing
This is a **P2** initiative — do incrementally between feature sprints, not as a dedicated sprint. Each refactor PR should be small, tested, and shippable independently.

---

### R7. UX Overhaul

> **Goal:** Elevate the user experience from functional MVP to polished consumer app. Address rough edges, inconsistencies, and missing polish identified through user testing and founder feedback.

#### Visual Design
- **Design system** — Establish a formal design system: color palette, typography scale, spacing scale, shadow/elevation levels, border radii. Partially done: CSS variables for all semantic colors (brand, bg, text, border, surface, error, success, warning, info, neutral-bg), light/dark theme, border radius scale, shadow scale, z-index scale, animation durations in styles.ts.
- [x] **Dark mode** (REMOVED 2026-11-04, owner decision: Groflo is light only) — was a user-togglable dark mode. Panel consensus: 5/7 want it, especially for late-night grocery planning. ✅ Done: CSS variables, dark/light toggle in profile
- [x] **Loading states** — Skeleton loaders for list (shimmer animation). ✅ Done: home screen skeleton loaders
- [x] **Empty states** — Improved empty states with illustrations and CTAs: SharedListScreen (emoji + context message), EarningsScreen (CTA to navigate to list). ✅ Done
- [x] **Error states** — ErrorBoundary with reload CTA, offline detection banner, optimistic rollback with error toasts. ✅ Done

#### Navigation & Information Architecture
- [x] **Bottom tab bar** — Persistent bottom tabs (List, Penny, Share, Profile). ✅ Done: BottomTabBar component with swap count badge
- [x] **Screen transitions** — Slide/fade transitions between screens. ✅ Done: ScreenTransition component with fade, slide-in, slide-out, reduced-motion support
- [x] **Deep linking** — Direct URLs to specific screens with pushState/popState routing. ✅ Done: SCREEN_PATHS mapping

#### Interaction Polish
- [x] **Pull-to-refresh** — On list screen with touch gesture detection. ✅ Done
- [x] **Swipe gestures** — Swipe-to-delete on list items with red delete reveal, 80px threshold, haptic feedback, optimistic delete with rollback. ✅ Done
- [x] **Keyboard shortcuts** — Escape closes modals/sheets, Enter to send. ✅ Done
- [x] **Optimistic updates** — Toggle, delete, edit, claim, urgent, and clear all use optimistic updates with rollback on failure. ✅ Done
- [x] **Offline detection** — Banner when offline, auto-refresh on reconnect and visibility change. ✅ Done (full offline caching still pending)

#### Penny Personality
- [x] **Richer animations** — Penny avatar expressions (happy, thinking, excited) based on context. ✅ Done: PennyAvatar `mood` prop with CSS animations (pulse for thinking, glow for happy, bounce for excited), prefers-reduced-motion respected, wired in PennyBar (thinking state during typing).
- [x] **Contextual suggestions** — Time-of-day greetings, weekend-specific messages, repurchase nudges, idle nudges. ✅ Done
- [x] **Celebration moments** — Confetti on first swap, "You're done!" overlay with savings total, fireworks on all-done, haptic feedback on department completion. ✅ Done. *Superseded (owner decision, prototype v2, lane swap-ux):* one interruption at a time on Home; confetti, the done overlay, the first-swap line, the post-swap share card, the NPS-on-open modal and the milestone modal are removed (NPS now asks after a receipt; Wrapped is a link on Savings). Penny's line carries milestones.

#### Accessibility
- [x] **Screen reader audit** — Full VoiceOver/TalkBack walkthrough of every screen. All interactive elements have aria-labels, all modals/sheets have focus traps and role/aria-modal, skip navigation link, main landmark, contextual aria-labels throughout. No icon-only buttons without labels, no unlabeled inputs, no clickable divs without role/tabIndex. ✅ Done
- [x] **Reduced motion** — `prefers-reduced-motion` respected in screen transitions. ✅ Done
- [x] **Font scaling** — rem-based font scale (FONT_2XS through FONT_3XL) in styles.ts. All user-facing components + App.tsx converted from px to rem (456→149 occurrences, remaining are admin-only views + decorative emoji sizing). ✅ Done
- [x] **Color contrast** — WCAG AAA compliance for text colors. ✅ Done: text-secondary 7.23:1, text-tertiary 4.58:1 (AA), info/warning darkened, dark theme brand/tertiary/info improved. All primary text meets AAA; secondary/tertiary meet AA minimum.

#### Performance
- [x] **Code splitting** — 12 screens lazy-loaded via React.lazy, main bundle 740→486KB. ✅ Done
- [x] **Vendor chunking** — React/ReactDOM in separate cacheable chunk (140KB). ✅ Done
- [x] **Immutable cache headers** — Hashed static assets get 1-year Cache-Control immutable. ✅ Done
- [x] **Chunk preloading** — Adjacent tab screens preloaded via requestIdleCallback after home loads. ✅ Done

#### Priority & Timing
This is a **P1** initiative — should be planned as a dedicated sprint (or spread across 2 sprints) after core revenue features stabilize. The bottom tab bar and design system are highest-impact items.

---

### From Nice-to-Have

- **Cloudflare CDN** — Free tier in front of Railway. No code changes needed. Setup: point DNS to Cloudflare, SSL "Full (strict)", cache static assets. Instant perf + security win. ~30 min of config.
- [x] **Savings Share Card** — Canvas-based shareable PNG (1080x1350 Instagram portrait) showing monthly savings, swap stats, branding. Uses Web Share API with file on mobile, downloads on desktop. ✅ Done

### From Not In Scope

- **Postgres migration** — SQLite is correct until ~200 DAU or funding. See architect review.
- **Monorepo consolidation** — Evaluated merging thrift.ly (Netlify) and vibeflourishing into pennyai repo. Decision: **keep separate.** Reasons: different deploy targets (Netlify vs Railway), different dependency versions (React 19 vs 18), different deploy cadences, shared components are theoretical not actual, and monorepo overhead is a distraction pre-PMF. Revisit only if shared component reuse becomes a real bottleneck.

---

## Not In Scope (Explicitly Deferred)

- **Horizontal scaling** — Single instance is fine for current scale. (Its old second reason, SQLite, is gone: PostgreSQL since 2026-04-13.)
- **Recipe parsing / meal planning** — Adjacent feature, not core to grocery list MVP.
- **Store price comparison** — **ADR:** For Swap MVP, savings are shown as "estimated savings based on national average price. Your store's price may vary." We accept this risk for v0. Store-specific pricing is Phase 3+ via Kroger/Walmart API integration. Focus group consensus (6/6) was that national average pricing = trust collapse, but launching with a disclosure is acceptable for proving the swap mechanism.
- **Push notifications** — SMS/email channels cover this. Revisit with native apps (Future).
  - **Updated 2026-12-13:** owner decision: household web push only, two nudges, opt-in and off by default (FIX_LIST build requirement 8). Push beyond those two nudges stays out of scope, and SMS is gone (owner decision 2026-10-07).

### Moved here on 2026-12-13

> Moved by the backlog-prune panel (seats C = Claude, X = ChatGPT, G = Gemini). An item moved only when two or more seats flagged it and the code on `main` or an owner decision confirmed it. One line per item says why. The full text follows, unchanged except that its headings are one level lower.

| Item | Why it is out of scope | Seats |
|---|---|---|
| 5. Feature Pause: Trip Planner | The Trip Planner is removed and Store Mode replaces it (owner decision). | C X G |
| 6. Feature Pause: Feedback Widget | Its SMS reason is gone and the widgets are disabled. Admin feedback goes to GitHub issues. | C X G |
| 10. Saved List Discovery Nudges | Three new prompts break "one interruption at a time" (owner decision). "Start from your usual" already offers My Groceries. | C X |
| 11. Auto-Generated "Your Regulars" List | "My Groceries" is already built from checked items. | C X |
| Convene backlog: SKU auto-accept threshold, Brand swap (P1), Deals feature (P2) | Auto-swapping a paid item works against the shopper's choice and the "Sponsored · Brand" label. Brand swaps and deals add mechanics and trust risk (fewest parts first). The decline-reason and 3-decline lines shipped with M1. | C X G |
| Extended Swap Types, rows 5 to 10 | More deal mechanics before the basic swap is proven (fewest parts first). Cashback is already how rebates work: paid after the receipt proves the purchase. | C X G |
| Ongoing: A/B Testing on Swap Design | Owner decisions fix the card (Sponsored · Brand, Why this?), and its button says Swap (content guide). | C G |
| R2. Trip Planner Discoverability | The Trip Planner is removed (owner decision). | C X G |
| Google OAuth + Unified Auth Experience | Sign-in is Clerk only (owner decision 2026-10-03). The old endpoints answer 410. | C X G |
| CEO Panel Tier 1: Category-tiered swap pricing | The fee is a flat $1.50 on every deal type (owner decision, `brand_ledger.go`). The tiers live on only as a minimum discount. | C X |
| Buy-vs-Build: Metabase for brand reporting | The portal's own reporting shipped (M9). | C X G |
| Buy-vs-Build: Veryfi for receipt OCR | Anthropic reads receipts. Add a processor only after measured failures. | C X G |
| M10. Shopper-to-Brand Lead Generation | Another post-swap interruption (one at a time, owner decision) and a separate consent business. | C X G |
| Swap Recommendation Engine | Not enough purchase data, and fewest parts first. | C G |
| Multi-level Guild | No revenue share to users (owner decision 2026-11-05). | C X G |
| Groflo Coupon Integration | A second deal supply is premature, and Groflo is now this company. | C X G |
| Tod/Scout AI Outreach | Sales are founder-led. | C X G |
| PopSavings.com Collaboration | Business development, not a build item. | C X G |
| M8. PennyWallet + Guild Payouts | No revenue share. Shoppers cash out by Venmo (owner decision). | C X G |
| Native iOS + Android apps (Capacitor) | Notifications are household web push only (owner decision), and offline shopping is on the web. | X G |
| F17: Affiliate Deal Share Links | Built around phone numbers and a second attribution and payout system. | C X G |
| Enterprise Brand Portal | Premature before 50 paying brands. | X G |
| Apple Sign-In | Sign-in is Clerk only (owner decision 2026-10-03). | C X G |
| Call Penny (Voice) | No Twilio or phone numbers (owner decision 2026-10-07). | C X G |
| Kroger API Integration, Walmart API Integration | They need retailer partnerships, and ordering is outside household coordination. | X G |

#### From CEO Panel Priority Reset

5. **Feature Pause: Trip Planner** — Deprioritize until data flywheel and household coordination narratives are proven. Trip planner is convenience-driven, not coordination-driven. Move to "Nice-to-Have" unless repositioned around household trip coordination.

6. **Feature Pause: Feedback Widget** — Operations stability concerns. Hold for 1+ week until SMS/email delivery is 99.9% reliable.

10. **Saved List Discovery Nudges** — Three contextual nudges to help users discover and use saved lists: (a) Post-trip save prompt ("Save this list for next time?") triggered at end of shopping trip; (b) Repeat-item detection — after 3+ weeks of 60%+ item overlap, Penny suggests "Save as 'Weekly Basics'?"; (c) New household member onboarding — "Your household has 3 saved lists" shown to newly joined members. All nudges must persist dismiss state per notification safety rules (localStorage + server-side flag, no re-prompt after dismiss).
    - Passes Gate 2 (household members discover shared knowledge), Gate 3 (save/dismiss signals feed Penny's understanding of user habits).
    - Files: `App.tsx`, `useChatState.ts`, `penny.go`
    - **Owner:** Product + AI + Frontend
    - **Timeline:** 1-2 weeks

#### P3 — Lower Priority

11. **Auto-Generated "Your Regulars" List** — System-maintained saved list based on purchase frequency analysis. When Penny detects 3+ shopping sessions with 60%+ item overlap, she auto-creates and maintains a "Your Regulars" list. Pure Gate 3 (data flywheel) feature — purchase frequency data compounds over time. Penny auto-maintains the list (adds items that become regular, removes items that drop off), but the user can edit freely. Penny proactively offers: "Your Regulars list has 12 items — want to load it?"
    - Passes Gate 3 (purchase frequency data compounds, Penny gets smarter about what's "regular" over time).
    - Files: `penny.go`, `db.go`, `handlers_parse.go`
    - **Owner:** Product + AI
    - **Timeline:** 1-2 weeks

#### Backlog (prioritized by convene)
- **SKU swap improvements:** auto-accept threshold setting, decline reason capture, 3-decline permanent suppression
- **Brand swap (P1):** product category taxonomy, brand equivalence mapping, bundle swap UI with "Swap all" + per-item undo
- **Deals feature (P2):** separate from swap flow, department classifier, frequency caps, dietary filtering, permanent dismiss

#### Extended Swap Types, rows 5 to 10

| Rank | Swap Type | Ship When | Revenue/Swap | Description |
|------|-----------|-----------|-------------|-------------|
| 5 | Brand-Level | Next sprint | $2.00-2.50 | Replace all items from a brand (needs product taxonomy) |
| 6 | Loyalty | Phase 3 | $0.50-1.00 | Repeat-purchase reward after initial swap |
| 7 | Ingredient-Upgrade | Phase 3 | $2.00-3.00 | Premium/healthier swap based on dietary profile |
| 8 | Cashback | Phase 3 | $2.50-3.00 | Post-purchase rebate via receipt scan |
| 9 | Bundle | Phase 3+ | $3.00-5.00 | Cross-category discount on 2+ related swaps |
| 10 | Department Placement | Phase 3+ (if ever) | CPM $3-5 | Redesign as "Deals" — highest trust risk |

#### Ongoing: A/B Testing on Swap Design
**Priority:** P1 — Revenue optimization
**Status:** Active, ongoing

Continuous A/B testing on swap card UI, copy, layout, and deal presentation to maximize take rate. Tests include:
- Card layout variations (compact vs expanded, badge placement)
- CTA copy ("Swap" vs "Try it" vs "Save $X")
- Price display format (total price vs unit price emphasis)
- Why panel: auto-expanded vs collapsed
- Badge colors and positioning for BOGO/Trial/Seasonal
- Swap suggestion timing (immediate vs delayed after item add)

Results feed directly into swap acceptance rate metrics. Target: 8%→15% acceptance rate through iterative design optimization.

#### R2. Trip Planner Discoverability

> **Removed (owner decision, prototype v2, lane swap-ux).** The Trip Planner entry point and sheet are gone; Store Mode replaces them. Kept here as history.
**Size:** S (2-3 days)
**Priority:** P3 — Quality of life
**Status:** Done (v1 — inline banner)

**Description:**
The trip planner is buried in an action sheet that users don't know to open. Penny should proactively suggest planning a trip when the list has 5+ items, or when the user says things like "I need to go shopping" or "heading to the store."

**CX Insight:** Users who use trips are 3x more engaged (they come back for the "done shopping" flow). But most users don't know trips exist.

**UX Notes:** A subtle, dismissible prompt near the bottom of the list — not a modal. Something like "Ready to shop? Plan a trip" that appears contextually. Penny can also mention it conversationally.

**Architect Notes:** Add trip suggestion logic to the parse response — when the list grows past a threshold or user mentions shopping, Penny can include a trip CTA in her response.

**Acceptance Criteria:**
- Penny suggests a trip when list has 5+ unchecked items (at most once per session)
- "Plan a trip" appears as a tappable suggestion in Penny's response
- Dismissing the suggestion remembers the preference for that session

---

#### Google OAuth + Unified Auth Experience

##### Google OAuth Infrastructure (P0) — DONE
- ~~GCP project created: **Thriftly** (ID: `thriftly-489605`) under thrift.ly org~~
- ~~OAuth client created: `116812213585-oehqe9jgb8akl861numamhvehn2t5umh.apps.googleusercontent.com`~~
- ~~Authorized origins: `http://localhost:5173`, `http://localhost:8080`~~
- ~~Authorized redirect URIs: `http://localhost:8080/auth/google/callback`, `http://localhost:5173/auth/google/callback`~~
- ~~OAuth consent screen published to production (any Google user can sign in)~~

##### Google OAuth Local Testing (P0)
- Add `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` to local `.env` with the new credentials
- Verify Google OAuth login flow works end-to-end locally (consent screen → callback → session created)
- **Why:** Google OAuth has been coded but never tested with real GCP credentials. Must work before production.

##### Google OAuth Production Deploy (P1)
- Add production origins and redirect URIs once Railway deploy domain is confirmed
- Verify end-to-end on production
- **Why:** Local-only OAuth is useless without production URLs.

##### Login with Google — Profile Auto-Population (P0) — DONE
- ~~On Google sign-in, auto-populate the user's **profile photo**, **display name**, and **email** from Google's OAuth response~~ — Already implemented: `resolveOrCreateUser()` stores name+email, `maybeStoreGooglePhoto()` fetches and stores profile photo
- ~~Profile photo should appear immediately in nav bar, profile page, and household member lists~~ — Working via `/api/avatar/{userID}`
- ~~Email should be stored and linked to the account automatically~~ — Working via `resolveOrCreateUser()`
- ~~If user already has a profile photo, Google photo becomes the default only if they haven't set one~~ — `maybeStoreGooglePhoto()` checks for existing photo before storing

##### Unified Auth: Easy & Delightful Multi-Method Linking (P0) — DONE
- ~~**Signed up with Google/email?** → Penny prompts to add phone for SMS~~ — `ob_link_phone` flag, session 2+, one-time dismissible, navigates to Profile
- ~~**Signed up with phone?** → Penny prompts to add email~~ — `ob_link_email` flag, session 2+, one-time dismissible, navigates to Profile
- ~~All prompts are one-time, dismissible, non-blocking~~ — Uses onboarding flags (localStorage + server sync) same as other nudges

##### Account Merging — Simple & Safe (P1) — DONE
**Current state:** `resolveOrCreateUser()` auto-merges accounts by matching email with full data conflict resolution.

*Removed 2026-10-03: the merge path went with the legacy sign-in methods. Sign-in is Clerk only; email is never a matching signal.*

**Completed:**
- ~~When a merge happens, clearly tell the user~~ — Penny shows "Welcome back! I linked your [method] account to your existing Thriftly account."
- ~~**Household dedup on merge**~~ — `mergeHouseholds()` removes duplicate/orphaned household memberships automatically.
- ~~**Conflict resolution**~~ — `mergeUserData()` handles list items (union with quantity merge), profile photos (keep newest), display names (prefer manually set via `name_source` column), saved lists, brand preferences, swap events/rebates.
- ~~**Merge audit trail**~~ — `account_merges` table logs every merge with JSON `data_actions` detailing what was preserved/dropped. 12 tests cover all scenarios.

---

#### From CEO Panel Strategic Recommendations, Tier 1

- [x] **Category-tiered swap pricing** — $1.00 (economy) / $1.50 (standard) / $2.50 (premium) per parent category, enforced in deal creation with `getCategoryPricingTier()`, `GET /brand/pricing-tiers`

#### From Buy-vs-Build, BUY NOW

| Area | Current State | Replace With | Effort | Saves | Cost |
|------|--------------|-------------|--------|-------|------|
| **Brand reporting (M9)** | Not built (1-2 week estimate) | **Metabase OSS** on Railway | Half day | M9 entirely | $5/mo |

#### BUY LATER — When Phase 3 starts

| Area | Current State | Replace With | Effort | Cost |
|------|--------------|-------------|--------|------|
| **Receipt OCR (M7 partial)** | Not built (Textract+Claude planned) | **Veryfi API** for OCR layer | 1 day integration | ~$0.08/receipt |

> Veryfi replaces the Textract OCR layer only. Fraud detection, perceptual hashing, swap verification, and evidence retention are still custom-built.

#### From Nice-to-Have

- **M10. Shopper-to-Brand Lead Generation** — Post-swap opt-in "Want a coupon from [Brand]?" prompt. $3-5 per consented lead. Consent-driven, not intrusive. Second revenue stream — revisit after core swap economics are proven.
- **Swap Recommendation Engine** — ML-based swap suggestions based on user purchase history. Requires receipt data (M7) at scale. Phase 4+.
- **Multi-level Guild** — Extend Guild earnings beyond direct referrals (2-level, 3-level). Requires careful MLM smell-test UX. Phase 4+.
- **Groflo Coupon Integration** — Pull deals from Groflo's coupon repository as a supply source for Penny Swaps. Currently deals are manually seeded; Groflo API integration automates supply. Phase 4+.
- **Tod/Scout AI Outreach** — Automated LinkedIn outreach to CPG brand managers using wattdata.ai's 580M contact records + Scout's social graph. Not needed while Andy does founder-led sales. Revisit at 50+ brands.
- **PopSavings.com Collaboration** — Tim Connors' parallel project with similar swap mechanics. Potential deal inventory sharing or product merge. Revisit after proving Thriftly's swap model independently.

#### From Future

- **M8. PennyWallet + Guild Payouts** — Wallet tracking swap savings + Guild referral revenue (30% of swap revenue from referral tree; the 30% share was removed by owner decision 2026-11-05). Payouts via Stripe Connect. Requires significant infrastructure (Stripe Connect, ACH, wallet UI, guild_tree). **Revisit at $5K MRR.** For now, track Guild earnings as points/credits redeemable against Thriftly features (avoids money-transmitter complexity).
- **Native iOS + Android apps (Capacitor thin client)** — Wrap existing React SPA in native WebView using Capacitor. No rewrite needed — single codebase ships to App Store + Google Play. Unlocks push notifications, offline mode, camera access for receipts, and App Store distribution/trust. Product team consensus: L-sized (4-6 weeks), gate behind $5K MRR / PMF. Three focus group panels (21 participants) confirmed: App Store presence = trust signal (especially for skeptics/non-tech users), offline access is the killer justification, push notifications are the #1 requested feature (4/7 in two panels). Bridge with PWA improvements (service worker caching, web push) in the interim. Keep web app fully functional — don't kill the website. Consider Capacitor plugins: `@capacitor/push-notifications`, `@capacitor/camera`, `@capacitor/filesystem` for offline. Apple Sign-In required for App Store submission (see separate entry below).
- **F17: Affiliate Deal Share Links** — When a brand creates a deal, generate a shareable link (e.g., `thrift.ly/d/abc123?ref=brand_user_42`) that the brand can distribute via Klaviyo, email, or social. When a consumer signs up or accepts a deal through that link, the referrer gets affiliate credit. Integrates with existing referral system. Enables brands to leverage their existing customer base for distribution. Needs attribution model design and payout terms. Size M, P3.
- **Enterprise Brand Portal** — Multi-user team accounts, SSO, invoicing (not credit card), geographic targeting, demographic targeting, API access. Required for P&G-tier brands. Target: after 50+ paying brands.
- **Apple Sign-In** — Required for iOS App Store submission if app offers other social logins. Add when native iOS app ships.
- **Call Penny (Voice)** — Let users call Penny's phone number and interact via voice. Requires Twilio Voice + speech-to-text + text-to-speech integration. Would enable hands-free list management while driving or cooking.
- **Kroger API Integration** — Connect to Kroger's API for real-time pricing, product availability, and online ordering. Enables price-aware suggestions, store-specific stock checks, and "add to Kroger cart" from the list. Requires Kroger Developer Portal partnership.
- **Walmart API Integration** — Connect to Walmart's Open API for pricing, availability, and cart integration. Similar benefits to Kroger: price comparisons, stock checks, and direct ordering. Would unlock price comparison across retailers when combined with Kroger.
