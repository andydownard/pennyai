# Groflo Backlog

**Last updated:** 2026-12-13 (backlog-prune panel of Claude, ChatGPT and Gemini seats: an item left only when two or more seats flagged it and `main` or an owner decision confirmed it). Owner questions are in [INBOX.md](./INBOX.md).

---

## P0 — Ship Now

| # | What | Why | Size |
|---|------|-----|------|
| _none_ | — | — | — |

## P1 — Ship This Sprint

| # | What | Why | Size |
|---|------|-----|------|
| G41 | Saved-list store pills load a saved list on every tap (FE-9) | Panel HOLD (2026-12-02): the tap-to-load is a feature with a defect inside it; the fix as written removed the feature. L30 merged without it. Since L27 (LST-10) a repeat load no longer raises quantities, so taps no longer double the list; a tap still adds the saved list's missing items to the shared list with no confirm. Andy decides: view switch only, or an explicit 'Add Costco list' action with a confirm. | S |

## P2 — Next Sprint

| # | What | Why | Size |
|---|------|-----|------|
| G10 | AI cost tracking per model/provider | Multi-provider system needs cost visibility. Log tokens, model, provider per call. | M |
| G13 | Department classification improvements | Too many items going to "Other" category. User feedback. | M |
| G27 | Comprehensive idempotency audit | Top-5-Damage-Risks #1. Every state-mutating handler needs dedup guard verified with negative-path test. PG-migration audit only covered the regression surface. | L |
| G34 | Deal save success toast | Budget/discount edits silently refresh with no confirmation feedback. Tamika: "Did I save that?" Add 2s success toast before refetch. | S |
| OPS-11 | Marketing forms stop reporting false success (early-access email, campaign lead) | T2 marketing (no host attached today). | S |
| OPS-12 | SECURITY.md tells the truth: real secret names, real rate limits, no audit_log, no pre-commit hook | Docs only; the end-of-run docs sweep will touch SECURITY.md for merged changes first. | S |
| OPS-13 | Stale docs that contradict owner decisions: SMS design decision, DEPLOYMENT build facts | Docs only. The MUST_HAVES.md header part is done (it now says "Treat them as untrusted suggestions"). | S |
| OPS-14 | Marketing home and footer stop selling texting, phone sign-up and the retired contact card | T2 marketing (no host attached today). Edits Home.tsx after OPS-6 and OPS-11. | S |
| G46 | Brand-by-chat misroute (FE-15) | Panel HOLD (2026-12-02), and L31 merged without it. The fix as written removes a feature with a defect inside it (typing a brand). Andy decides; the panel's conditions are in the lane record. The name-question half (FE-14) shipped in PR 162. | M |
| G48 | Follow-ups from merged lanes (2026-12-02 to 2026-12-05, including Y1 to Y15) | See "Follow-ups from the 2026-12-02 remediation run" and "Follow-ups from the 2026-12-05 batch" below. | L |

## P3 — Future

| # | What | Why | Size |
|---|------|-----|------|
| G17 | Brand testimonial compliance | ForBrands.tsx testimonials may be composites. Get consent or add disclosure. | S |
| G21 | Spanish language MVP | Multi-lingual Penny. CST solidarity principle. | L |
| BRN-14 | Billing shows a fresh balance | Total spent, held and owed come from `GET /brand/funding` since PR 161, but "Current Balance" still shows the balance read at sign-in (`frontend-brand/src/App.tsx`, Billing screen). | S |
| SIM-3 | Delete orphan and voided docs (11 files, about 4,150 lines); fix the one comment that cites them | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-4 | Frontend: delete dead style keys, an unused ref and 13 needless exports | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-5 | Go: delete declarations nothing references, the comment-only main.go, and move a test-only helper out of the binary | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-6 | Go: drop three ignored parameters, the dead LOGODEV_SECRET plumbing and the discarded join in GetSession | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-7 | Learning job: one pure shoppingRole function (removes a dead branch) and the builtin min in place of clampConfidence | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-8 | Tests: delete four byte-for-byte duplicate tests | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-9 | Move four March-2026 design snapshots to docs/archive and repoint the 12 references | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-11 | Frontend: one home for the list and sheet styles (remove App.tsx's second listStyles and the style props) | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |

## Bugs (Open)

| # | What | Why | Size |
|---|------|-----|------|
| B-R6 | CI pinned to Ubuntu 24.04 | On 2026-12-05 GitHub moved `ubuntu-latest` to 26.04, and Playwright has no Chromium build for it. CI and the uptime monitor now run on `ubuntu-24.04`. (The uptime test failure that day was a data race in the test, caught by `-race`, and is fixed.) Before 24.04 retires, upgrade Playwright and move back to `ubuntu-latest`. | S |

## Follow-ups from go-live review 2026-10-03

Raw follow-ups from the go-live review. Not yet triaged into P0-P3.

- The marketing site has no host: `app.groflo.io`, `brands.groflo.io`, `penny.rallytasks.com` and `groflo.io` are not attached to any service. (The brand portal is served at `/brand/` since PR 158.)
- `sessions.role` always stores `'user'`, so `auth_method` reads back as "user".
- Clerk bot protection loads from `challenges.cloudflare.com`, which is not in the CSP.
- Decide the branch and promotion model. Railway deploys `main`; the documented `main` → `staging` → `production` model no longer matches.

## Follow-ups from the 2026-12-02 remediation run

Raised by the lanes that merged. Not yet triaged into P0-P3.

- **Money and swaps.** `decline_swap` stores a client-supplied item and deal id with no offer check, outside a transaction, ignoring errors (REB-D7). `verifySwapPurchases` matches brand, product, pack size, store and date on a durable trip since PR 160 (TECH_DESIGN_PENNY_SWAPS.md 12.9); one line proves one swap and one swap event has one live rebate. `checkDealsForItems` ignores an error from the `offered` INSERT. The one-per-household fully_free gate can be bypassed by leaving the household (record the household on the accepted event). Seeded demo rows paused or exhausted at boot get no stamp, so a later admin reactivation is paused again on the next boot; swaps accepted against demo deals can still be verified by receipt (`handlers_receipt.go:228`). `TestFullyFree_BudgetExhaustedOnVerify` is vacuous for user-2. `admin_test.go:435` comment says seed data comes from `initDB`. `rebates_pending_cents` still sums unproven rows.
- **Allergens.** The synonym map is one-directional and misses common forms ('tree-nuts', 'soybeans', 'soya', 'lactose', 'seafood', 'crustaceans', 'celiac').
- **Points.** Sock-puppet farming: each fresh account still earns its one referrer 10 points (PTS-7). `settings_test.go:970` comment still says "referral_points convert to a $10 Venmo payout". `handleInvite` creates a solo household before its rate-limit check. A solo user can no longer revoke invites or share links by leaving; consider an explicit revoke.
- **Brand portal.** Register is still check-then-insert, so two sign-ups with one email race to a 500, not a 409 (the badge and balance rows are one transaction since PR 161). Category report and competitive-position aggregates still count pending, rejected and paused deals. `POST /brand/subscription` has no rate limit. Brand feedback's hourly cap is check-then-act, and open registration allows 10 GitHub issues an hour per account. `handleBrandExport` swallows query and scan errors after the header. _(HYG-D7 fixed in PR 158: `getClientIP` uses the trusted rightmost hop and Cloudflare's `CF-Connecting-IP`; see SECURITY.md.)_ The embedded Cloudflare ranges (`cloudflare_ips.go`) need a refresh whenever Cloudflare publishes new ones.
- **Inbound email and AI.** `inbound_emails` is never pruned; store a SHA-256 of the Message-ID as the key; include image digests in the fallback hash. Emails over the hourly cap are dropped without telling the sender. `users.email` is not unique.
- **Places and avatars.** No global daily cap or cache for Google Places.
- **Lists and sharing.** No job moves an expired or exhausted deal off `active`; informational counts of active deals ignore `ends_at` and budget (`handlers_brand.go:387`, `handlers_brand_digest.go:136`, `metrics_jobs.go`). `App.tsx` toasts "Could not create share link" for every failure, hiding the new 429 sentence. `SharedListScreen.tsx` says links last 48 hours; the server gives 7 days. `shared_links.view_count` would count a post-sign-in refetch. `POST /api/saved-lists/{id}/share` has no rate limit. Saved-list merge is not atomic and has no rate limit; toggle, urgent, claim and edit have no per-user rate limit; the legacy no-body claim is check-then-act. Shared add-to-list and copy paths are not bounded. The `saved_lists_test.go` long-name comment is stale.
- **Frontend.** Receipts screen shows nothing while a photo is read (needs copy and a panel). A long receipt cannot be sent as more than one photo (from SPRINT_2_PLAN's Sprint 3 preview, now in `docs/archive/`). Stream retries at 30 s while a session is expired. Reconnect on the browser's `online` event. A new receipt resets an open receipt-detail view. Sign-in consent paragraph is still at opacity 0.7. Long unbroken tokens overflow the receipt line list at 375px. `openReceipt` and AdminScreen period changes have stale-response races. GET `/api/saved-lists` sends no `updated_at`. ~~The receipt review card is unreachable against the current server.~~ Since PR 160 the matcher sends uncertain lines to it.
- **Ops and CI.** Pin actions to commit SHAs. Add `static-brand/` to `.gitignore`. If the first e2e runs time out or lack `createdb`, raise the webServer timeout or install `postgresql-client`. Auto-redeploy has no cooldown.
- **Marketing.** Texting copy remains in `Home.tsx` (66, 256-263, 480, 724) and `Footer.tsx:13` (OPS-14). Google Analytics is not named in the mirrored Privacy provider list.
- **Final lanes (L12, L19, L24, L27 to L32, merged 2026-12-04).**
  - *Toasts (L31).* Some toasts still show the server's text: `App.tsx`, `HelpScreen.tsx:45`, `ProfileScreen.tsx:87`, `useSwapState.ts`, and the join prompt's refusal (`JoinPrompt.tsx:128`). The chat half (Try again sends once; the too-long sentence) shipped with W8, 2026-12-05.
  - *Brand portal (L12).* A brand can resume a deal an admin paused (resume needs only `paused` plus an approved review); admin pause needs its own status if it should stick.
  - *Admin metrics (L32).* The category-alert insert is atomic but not serialised across instances; add an advisory lock before running more than one instance. Some test fixtures still write the `phone` column.
  - *Database (L27).* Audit other handlers for the HYG-5 pattern: a pooled `s.db` call made while the same request holds an open transaction can deadlock a full pool.
  - *Trips (L30).* Finding or creating "My Groceries" is two client requests; two devices finishing at once can make two lists. Move find-or-create to the server, atomically.

## Follow-ups from the 2026-12-05 batch

Raised by the lanes that merged (W1 to W14, then Y1 to Y15). Not yet triaged into P0-P3. Items the Y lanes closed are in Shipped.

- **Swaps (W10, W1, W5).**
  - A 409 on swap accept shows "Something went wrong. Try again." and leaves the card, so the shopper can loop on it (needs a panel).
  - The SwapCard double-tap test is weak.
  - Done in PR 160 (TECH_DESIGN_PENNY_SWAPS.md 12.9): `fullyFreeReceiptPrice` prices from the claim's own `line_item_id`; a receipt dated before the accept proves nothing; one photo is one upload per household. Since the Fable re-check a retaken photo pays once per household (same date, total, line text and price), but one paper receipt photographed by two unrelated households can still serve both (Andy decides).
  - Claims written before PR 160 that had not paid are set to `superseded` once at deploy (Fable re-check), and the first boot reads their receipts again with the new matcher, which proves the acceptance from its line or asks the shopper. A receipt with no line for it proves nothing; no admin tool reviews those.
  - The admin deal PUT has no fully_free budget rule.
- **Chat (W8).**
  - The 8-second nudge's Try again is inert; consider dropping it (panel).
  - After a too-long refusal the text is gone from the box.
- **Claimed badge (W14).**
  - Trim the first name by grapheme (`Intl.Segmenter`), not by code point.
  - `ItemEditSheet` shows " is getting this" when the claimer has no name.
- **Copy (W13).**
  - The brand portal footer says "The AI shopping list for families" (`frontend-brand/src/App.tsx:432`; needs a panel).
  - Marketing pages still say "families".
- **AI (W2).**
  - On receipt_unverified the app says "Try a clearer photo?", which misleads during an outage. (Since Y4 a provider-side failure no longer uses a daily slot.)
  - LST-13 step 3 is still open.
- **Swipe delete (W12).**
  - Deleting from the edit sheet has no undo.
  - The name auto-save test in `profile.spec.ts` is flaky in the full suite.
- **Clear list (W7).**
  - `POST /api/list/restore` is not idempotent.
- **Metrics (W6).** Churn still uses sign-in time.
- **Second batch (Y1 to Y15).**
  - A/B analysis compares the mean among converters, so a count metric never shows a winner.
  - The learning job can re-cache a stale household context during a join or leave.
  - `htmlToText`: a nested hidden element of the same name can leak its text.
  - A future `go` statement could skip `safeGo`; add a lint test.
  - `receipt_grace_days` is not enforced and contradicts the 24-hour window.
  - The brand portal's "remaining" ignores reserved money.
  - Old pending fully_free rebates that no verified receipt line proves: reconcile or end them (Andy). Proven ones are retried since PR 161 (`retryProvenSettlements`).
  - Should a receipt postdate the swap accept? (Andy) Since PR 161 the photo must arrive at or after the accept. PR 160 (open) also lets the printed purchase date be the day before the accept, for time zones. Andy decides whether a purchase made before the accept earns the rebate.
  - Chat and receipt check-off should gate on `RowsAffected`.
  - `recordSignal` stores allergen values.
  - A 400 "Too many entries." shows a generic error.
  - How to show `checked_by` (panel).
  - `claimed_by` has the same cross-household exposure `checked_by` was built to avoid.

## Found by the backlog-prune panel (2026-12-13)

Gaps found while checking items against `main`. Not yet triaged into P0-P3.

- **The trip never records its store.** No code writes `shopping_trips.store_id` (the only INSERT, in `handlers_settings.go`, leaves it out). So aisle-order events always save an empty store and the per-store order (ROADMAP F3) never forms, and store-aware swap prices (ROADMAP L4, `getUserActiveStoreID`) never run.
- **Shared saved lists.** The copy and add-to-list endpoints exist (G3), but `SharedListScreen` shows no button for them. Build the buttons or retire the endpoints.
- **Brand money.** No email warns a brand that its balance is low before its deals pause (ROADMAP M5 asked for one at 20% remaining).

## Shipped

| # | What | When |
|---|------|------|
| G2, G14, G33, BRN-13, FE-4 (server half) | Confirmed by the backlog-prune panel: tests run on PostgreSQL only and CI runs the Go suite on `postgres:16` (G2); list rows show the quantity (×N, G14); a failed deal detail in the brand portal shows Try again (G33, PR 158); portal sign-in errors, session expiry and refused edits (BRN-13, PR 158); `POST /api/join` answers 409 `needs_confirm` before moving someone out of a shared household (FE-4, PR 163) | confirmed 2026-12-13 |
| — | Follow-ups closed: built `static/` is untracked; `og:url` uses the live host (PR 162) and `NavMenu` reads `VITE_BRAND_PORTAL_URL`; `currentUserId` and admin user ids are strings (PR 162); household allergen reads fail closed (PR 163); the founding badge and balance row are decided in one transaction (PR 161); the portal shows refused deal edits (PR 158); the marketing feedback widget is gone (PR 166); a claim needs a photo that arrived after the accept (PR 161); `handleListSwaps` uses the offer filter (PR 163); two dietary sheets check a revision (409 on a stale save); `SwapCard` prices fully_free deals by their rebate cap (PR 159) | confirmed 2026-12-13 |
| SIM-10 | `GROFLO_REBRAND_SPRINT.md` moved whole to `docs/archive/` (every phase was done or voided); `SPRINT_2_PLAN.md` and the March sprint notes went with it | 2026-12-13 |
| G28 (window) | Swipe delete Undo window is 5 seconds (Y1; owner decision 2026-12-05) | 2026-12-05 |
| — | The item sheet closes when its item leaves the list; "Clear checked items", save-then-clear and `DoneSummaryModal` send the ids shown; ambient chimes are skipped while Penny asks a question (Y1, Y15) | 2026-12-05 |
| — | `list_items.checked_by` and `checked_at` record who checked an item off; chat check and uncheck are household-scoped and conditional (Y2; owner decision 2026-12-05; no UI yet) | 2026-12-05 |
| REB-10, G32 | A fully_free accept reserves rebate plus fee for 24 hours; verify consumes the hold; a sweep releases each lapsed hold once (Y3; owner decision 2026-12-05) | 2026-12-05 |
| — | Billing, key and model errors fall back to the next provider; a provider-side receipt failure gives its slot back; receipt extraction is Anthropic-only (Y4; owner decision 2026-12-05) | 2026-12-05 |
| — | Inbound email is cleaned before the 8,000-character cap; longer text is cut and processed, with one guarded reply; attachment names leave the logs (Y5; owner decision 2026-12-05, panel GO WITH CONDITIONS) | 2026-12-05 |
| — | 'duplicate' rebate and claim rows leave user-facing sums and lists (Y6) | 2026-12-05 |
| HYG-11 | Background goroutines recover from panics; `adminPayoutLimiter` pruned; the activity backfill runs only on an empty table (Y7) | 2026-12-05 |
| HYG-17 | `POST /api/ab/event` stores only the key metric, one row per user per event, value clamped, 60 a minute (Y8) | 2026-12-05 |
| — | Three pgcompat bugs fixed and their tests un-skipped; custom `http.Transport` forbidden in production code; receipt tests isolated; `lint:vocab` blocks "family" and runs in CI (Y9) | 2026-12-05 |
| G30 | Penny asks about allergies and diets at the second item; "Allergies and diets" sheet and Settings row; household allergens reach Penny (Y13; panel GO WITH CONDITIONS) | 2026-12-05 |
| — | The scan job verifies fully_free rebates; a late refused rebate ends; no budget cut below spent plus reserved; 24-hour accept line (Y14; owner decisions 2026-12-05, PANEL-C) | 2026-12-05 |
| G28 | Swipe delete waits 10 seconds with Undo in Penny's bar; one DELETE, never a restore (W12; panel GO WITH CONDITIONS; the window is 5 s since Y1) | 2026-12-05 |
| G29 | Swap accept sends one request per tap; a 409 shows the generic toast (W10) | 2026-12-05 |
| G31 | The claimed badge names who is getting the item; the Edit label says it aloud (W14; panel GO WITH CONDITIONS) | 2026-12-05 |
| — | Chat Try again sends once; a message over 8,000 characters gets the server's sentence and no button (W8) | 2026-12-05 |
| B-R1 | "Household" or "someone", not "family", in user-facing copy; a test blocks the word (W13; panel GO WITH CONDITIONS) | 2026-12-05 |
| B-R3 | Inbound email text capped at 8,000 characters; email and parse logs carry no user text or address (W3) | 2026-12-05 |
| B-R5 | fully_free rebate capped at $100.00; budget must cover one rebate plus the fee (W5; message panel GO) | 2026-12-05 |
| REB-6 | One verified claim per swap, one per receipt line, one receipt per image, one live rebate per swap event, enforced by unique indexes (W1) | 2026-12-05 |
| HYG-12, HYG-13, HYG-14, LST-13 (steps 2 and 4), LST-14 | AI fallbacks receive images and run only on transient failures; the receipt verdict comes from Anthropic only; learned context fenced (W2) | 2026-12-05 |
| FE-19, FE-6 | The item sheet reads the item from the list; the invite QR carries the household join link (W9) | 2026-12-05 |
| LST-8, B-R2 | Clear stashes exactly what it deletes; undo takes the stash once; Penny's clear buttons send the ids she counted (W7) | 2026-12-05 |
| G24, G26, SIM-12 | pgcompat edge-case tests (three known bugs recorded as skipped); `npm run lint:vocab` (not in CI); SIM-12 already covered by `parse_async_guard_test.go` (W11) | 2026-12-05 |
| HYG-16 | DAU, WAU and MAU count activity days; four more limiters pruned; CohortsTab shows the ISO week (W6) | 2026-12-05 |
| B-R4, HYG-10 | Brand digest tests never reach SendGrid and pin one send per period; Go tests fail on any non-loopback request through `http.DefaultTransport`; Stripe Checkout has a 15 s timeout (W4) | 2026-12-05 |
| BRN-9, BRN-11 | Brand deal create and edit validate money, allow only pause and resume, and send edited live deals back to review; bug reports rate limited and deduped (L12; BRN-9 panel GO WITH CONDITIONS) | 2026-12-04 |
| PLT-8, PLT-10, PLT-11, HYG-18 | Logo proxy, HTTP server and SendGrid calls bounded; expired brand sessions and limiter entries pruned (L24) | 2026-12-04 |
| FE-4, FE-5, FE-25 | A share or join link never joins silently: it asks first and warns before leaving a household; the list, the household and the live stream follow a join (L19; panel GO WITH CONDITIONS; server half of FE-4 open) | 2026-12-04 |
| HYG-5, HYG-9, LST-10 | Upsert stays on its transaction; brand defaults need two distinct users; loading a saved list never raises a quantity (L27; LST-10 panel GO WITH CONDITIONS) | 2026-12-04 |
| LST-9, LST-16, LST-17 | Commands match exact names and whole words; a failed parse writes at most one short item; text over 8,000 characters is refused (L28; LST-9 panel GO WITH CONDITIONS) | 2026-12-04 |
| FE-8, FE-3 | Check-off and urgent send the wanted state; a failed list load says so (L29) | 2026-12-04 |
| FE-10, FE-11, FE-12, FE-18 | Done clears checked items only; toasts on every screen; no false first trip; a failed trip save clears nothing (L30; FE-12 panel GO WITH CONDITIONS; FE-9 held, G41) | 2026-12-04 |
| FE-16, FE-13 | Penny never repeats a raw server error; settings roll back on a failed save (L31; FE-16 panel GO WITH CONDITIONS; FE-14 and FE-15 held, G46) | 2026-12-04 |
| OPS-1, HYG-4, HYG-15, SIM-1 | Admin dashboard counts real data; category alerts deduped weekly; A/B resolve is final; ISO-week cohorts (L32) | 2026-12-04 |
| G36 | Share link join after sign-in: FE-25 shipped with L19, so LST-4 step 4 has its client half | 2026-12-04 |
| REB-1 | accept_swap requires a live offer, an owned item and a deal inside its window | 2026-12-02 |
| REB-4, REB-7, REB-12 | Receipt confirm trusts only the server match; verified rebates become payable after the hold; earnings hide foreign item names | 2026-12-02 |
| HYG-1 | No fake sponsored deals seeded on boot; the 8 demo deals paused once (`SEED_DEMO_DEALS` for local only) | 2026-12-02 |
| BRN-1, BRN-3 | Stripe webhook and deposit fail closed; brand CSV export carries no shopper ids | 2026-12-02 |
| PTS-1 (+LST-5) | Household-join points: one credit per joiner for life, inside the join transaction | 2026-12-02 |
| REB-2, REB-11 | fully_free fraud gates and allergen filter re-checked inside the accept transaction | 2026-12-02 |
| PTS-2, PTS-3 | Points redemption paused by default; referral claim is one referrer per user, new accounts only (panel GO WITH CONDITIONS) | 2026-12-02 |
| REB-8, REB-9 | Mark Paid issues exactly the rebates the admin saw; a pending rebate needs a verified receipt claim and its hold | 2026-12-02 |
| REB-5 | fully_free verification needs a server-verified receipt claim; the amount comes from the server | 2026-12-02 |
| BRN-2, BRN-4, BRN-6 | Brand feedback never reaches the repo; premium cannot be self-granted; category intel shows live deals only | 2026-12-02 |
| BRN-5, BRN-7, BRN-8, BRN-10 | Brand accounts: safe digest HTML, throttled registration, raster-only logos, login lockout | 2026-12-02 |
| PLT-1, PLT-2 | Inbound email: secret on every request, authenticated sender | 2026-12-02 |
| PLT-3, PLT-7 | Avatars need sign-in and household scope; Google Places proxy rate limited and bounded | 2026-12-02 |
| LST-3, PLT-6, HYG-3 | Penny updates keep department and quantity; receipt gate fails closed with fenced list data; API keys leave URLs | 2026-12-02 |
| LST-15, REB-3 (+LST-7) | No 202 without a live stream; pending swap offers respect the deal window and budget | 2026-12-02 |
| LST-4, LST-6 (+PTS-4) | Share links reuse one invite under the cap; invites die when their creator leaves (panel GO WITH CONDITIONS; see G36) | 2026-12-02 |
| FE-1, FE-2 | List stream reconnects and catches up; Snap your receipt works | 2026-12-02 |
| FE-21, FE-24, FE-7, FE-17, FE-23, FE-20 | Service worker, receipt review defaults (panel GO WITH CONDITIONS), earnings date, saved lists, legal links, admin tabs | 2026-12-02 |
| OPS-2, OPS-4, OPS-5 | Uptime monitor tells the truth; CI runs Playwright and builds the brand portal; scripts fail when they should | 2026-12-02 |
| OPS-3, OPS-6, OPS-9, OPS-10 | Legal and marketing copy stop promising a wallet, cash-out, revenue share and texting; marketing feedback function answers 410 (panel GO WITH CONDITIONS) | 2026-12-02 |
| PTS-5, PTS-6, PTS-8 | Rate limits on join, leave, claim and redeem; leave and repeat join idempotent; "household", not "family" | 2026-12-02 |
| PLT-5 | Inbound email processed once per Message-ID and rate limited per user | 2026-12-02 |
| LST-1, LST-11, LST-18, LST-19 | Check-off, urgent and claim take a target state; edits household-scoped; brand-resolve and saved lists bounded | 2026-12-02 |
| — | Texting and phone numbers removed (Twilio, SMS webhook, invite texts, digest, consent, vCard; `/api/sms`, `/api/me/sms-consent`, `/api/penny.vcf` answer 410; admin and feedback by Clerk id only) | 2026-10-07 |
| — | PostgreSQL migration (SQLite → Postgres, shared timpager users table) | 2026-04-13 |
| — | Multi-provider AI (Anthropic → Gemini → OpenAI fallback, model tiering) | 2026-04-13 |
| — | Monorepo consolidation (thrift.ly → marketing/) | 2026-04-13 |
| — | penny.rallytasks.com URL support | 2026-04-13 |
| — | main/staging/production branch strategy | 2026-04-13 |
| — | Repo transfer to rallytasks org | 2026-04-13 |
| — | AI-powered receipt fraud protection (11-point check) | 2026-04-13 |
| — | Brand fraud protection marketing copy | 2026-04-13 |
| — | R2/Cloudflare keys configured | 2026-04-13 |
| — | Email campaign templates extracted from thrift.ly | 2026-04-13 |
| G1 | Prompt injection sanitization + output filtering (sanitizeAIInput, sanitizeAIOutput, boundary markers, HTML strip, field validation) | 2026-04-13 |
| G3 | Saved List Sharing via Link (fork/copy, brand fidelity, merge dedup, 12 tests) | 2026-04-13 |
| — | Phone column rename (`phone_number` → `phone`) across all handlers + tests — schema owned by timpager | 2026-04-16 |
| — | PG idempotency fixes: `INSERT OR IGNORE` → explicit `ON CONFLICT (...) DO NOTHING` on auth_methods, savings_milestones, swap_propagations | 2026-04-16 |
| — | PG case-sensitive search: 9 sites migrated `LIKE` → `ILIKE` with `sqliteCompat()` rewriter for SQLite test path | 2026-04-16 |
| — | PG `Atoi` on UUID path removed from `handleAvatarGet` | 2026-04-16 |
| — | Marketing whitespace bug (useOnScreen default `visible=true` for above-fold) | 2026-04-16 |
| — | FeedbackWidget duplicate-render guard | 2026-04-16 |
| — | Email template rebrand-direction fix (`groflo-transition.html`) + CAN-SPAM physical address | 2026-04-16 |
| — | Brand vocabulary drift sweep (useAuthState, PennyBar, PennySettingsScreen, ShareScreen, marketing Home + ForBrands) | 2026-04-16 |
| — | `INSERT OR REPLACE` panic guard in `pgcompat.go` (silent strip previously could turn upserts into duplicate-key crashes) | 2026-04-16 |
| — | Regression test file `regression_pg_migration_test.go` (5 tests: idempotency x3, ILIKE, avatar UUID) | 2026-04-16 |
| — | Brand portal seed crash: `ends_at` text→TIMESTAMPTZ cast (`schema.go:1641`) — was silently failing `bogo` deal seed on every cold start | 2026-04-18 |
| — | Brand portal `frontend-brand/CLAUDE.md` rebrand (Thriftly→Groflo, `brands.thrift.ly`→`brands.groflo.io`) | 2026-04-18 |
| — | Brand portal `smallBtn` tap target 4px→8px padding to clear 44px WCAG target (Pause/Resume/Delete/Details buttons) | 2026-04-18 |
| — | Brand portal CreateDealForm `min` validation on discount / budget / offer price / competitor price inputs | 2026-04-18 |
| — | Brand portal logo upload `reader.onerror` handler + ref reset for retry | 2026-04-18 |
| — | Brand portal empty state copy warmed up (names Groflo shoppers) | 2026-04-18 |
| — | Consumer vocab drift: "group" → "household" in leave-confirm dialog (App.tsx:2502, ShareScreen.tsx:267) | 2026-04-18 |

## Not In Scope

| # | What | Why |
|---|------|-----|
| G4 | Brand portal campaign lead hand-off | Its target `brands.groflo.io` has no host; the portal is served at `/brand/` (owner decision 2026-12-13), and the marketing site that sends the lead has no host. |
| G7 | Email campaign CRM integration | The templates sell "No more receipts" and "families", against owner decisions (the photo is a receipt; say household), and the marketing site has no host. |
| G22 | Marketing Home.tsx body copy + alt text sweep | The body now reads as consumer copy and has alt text; its texting lines are OPS-14; the marketing site has no host. |
| G8 | Saved List Discovery Nudges | Three new prompts break "one interruption at a time" (owner decision); "Start from your usual" already offers My Groceries on an empty list. |
| G9 | Auto-Generated "Your Regulars" List | "My Groceries" is already built from checked items, and "Start from your usual" offers it. |
| G11 | R2 receipt image storage | Receipts keep a hash, not the image (`schema.go`), so there is nothing to move. |
| G12 | Brand portal fake waitlist fix | Brands sign up at `/brand/`; fix `ForBrands.tsx` only if the marketing site gets a host. |
| G15 | Group shopping chat notifications | No texting (owner decision 2026-10-07); household web push replaces it (two nudges, owner decision). |
| G16 | Go module rename thriftly → groflo | Internal only, no user effect, and it touches every Go file. |
| G18 | Supabase migration for marketing site | A second database for a site with no host. |
| G19 | Circuit breaker for external services | Twilio is gone, AI falls back across providers (`ai_providers.go`), and every outbound client has a timeout. |
| G20 | Kroger MCP integration | Needs a retailer partnership; logos come from the brand logo cache. |
| G25 | Visual regression suite | Three of its eight baselines are unhosted marketing pages; PR 162's text-size and tap-target tests cover the real regressions; screenshots add a flaky part. |
| G35 | Wire revenue events to timpager | Timpager and `pushRevenueEvent` were removed 2026-10-03. Revenue reporting to Rally, if wanted, is a new item for Andy. |
| — | Trip Planner follow-ups (`formatTripTime` shows today as "Tomorrow") and Mark Paid's 409 message | Owner decisions: Store Mode replaces the Trip Planner; "Paid" shows only after an admin records the Venmo transfer, which replaces Mark Paid (PR 165). |
| — | Trip Planner | Convenience-driven, not coordination-driven. Doesn't pass Gate 2. |
| — | Department Placement (CPM ads) | Highest trust risk. Erodes Penny's value proposition. |
| — | Dark mode | Doesn't pass Gates 2/3. |
