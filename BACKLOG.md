# Groflo Backlog

**Last updated:** 2026-12-04 (review remediation run of 2026-12-02, every lane merged; owner questions from that run are in [INBOX.md](./INBOX.md), 2026-12-03)

---

## P0 — Ship Now

| # | What | Why | Size |
|---|------|-----|------|
| _none_ | _G2 PostgreSQL test coverage in progress — see CURRENT_SPRINT_ | — | — |

## P1 — Ship This Sprint

| # | What | Why | Size |
|---|------|-----|------|
| G4 | Brand portal campaign lead hand-off | marketing/campaign-lead.mts redirects to brands.groflo.io but portal doesn't read params. | S |
| G5 | Data migration: SQLite → Postgres | Script ready (scripts/migrate_sqlite_to_postgres.sh). Need to execute against production. | M |
| G6 | Deploy pennyai to timpager Railway canvas | Service created, vars set. Need source repo connected + first deploy. **Superseded 2026-10-03:** pennyai deploys from Railway project `rally`, service `pennyai`, branch `main`. | S |
| G7 | Email campaign CRM integration | 13 templates ready in marketing/emails/. Need Klaviyo/SendGrid wiring. | M |
| G22 | Marketing Home.tsx body copy + alt text sweep | Hero h2 fixed; body copy at line ~724 still reads as B2B SaaS. PMM/Brand PM pass. | S |
| G23 | Twilio webhook redelivery dedup | `sendSMSReply` in handlers_webhook.go:371,377,408,470,476,494 fires without message-ID dedup. Twilio retries on timeout → duplicate SMS. Store `twilio_message_id` with UNIQUE before reply. | M |
| G28 | Swipe-delete undo toast | `ItemRow.tsx` deletes on swipe >80px with no recovery. Add 5-second undo toast rather than confirm modal (preserves one-handed flow for Tamika). | S |
| G29 | Swap accept in-flight state | `SwapCard.tsx` submit button has no loading/disabled state; network lag → double-tap → duplicate swap_events. Add submitting guard + 409-aware error toast. | S |
| G30 | Penny dietary capture in onboarding | Priya dealbreaker: allergen field absent from OnboardingOverlay, so Penny has nothing to remember. Needs panel convene + `user_dietary_profiles` pre-pop. | M |
| FE-4 (server half) | Server guard for /join: 409 needs_confirm when the caller's household has other members | No planner specified it with tests. L19 shipped the client prompt only: it warns from `GET /api/settings` and sends confirm_leave: true, and when that read fails it shows no warning (fails open). The server still moves anyone who posts a valid code. It changes the join contract for old clients, so it needs its own backward-compatibility test; Andy decides whether to build it (INBOX.md). | S |
| LST-13 (steps 2 and 4) | Receipt verdict only from the model that saw the image (Anthropic), with a separate receipt_unverified error | It belongs with the AI fallback lane (HYG-12, HYG-13). L15 shipped the fail-closed verdict. Pinning the provider makes scans fail during an Anthropic outage and needs handlers_parse.go. | M |
| REB-6 | Storage-level uniqueness for verified swap claims and for receipts per user and image | Re-scored T1 -> T2: defence in depth behind handler guards that L02 and L09 add. Needs schema.go, handlers_receipt.go and handlers_parse.go after L02, L06 and L25. | M |
| G41 | Saved-list store pills load a saved list on every tap (FE-9) | Panel HOLD (2026-12-02): the tap-to-load is a feature with a defect inside it; the fix as written removed the feature. L30 merged without it. Since L27 (LST-10) a repeat load no longer raises quantities, so taps no longer double the list; a tap still adds the saved list's missing items to the shared list with no confirm. Andy decides: view switch only, or an explicit 'Add Costco list' action with a confirm. | S |
| G32 | fully_free concurrent-budget race | `handlers_parse.go:62–84` skips debit for fully_free; two concurrent accepts can both pass. Move select + budget check into atomic conditional UPDATE. | S |

## P2 — Next Sprint

| # | What | Why | Size |
|---|------|-----|------|
| G8 | Saved List Discovery Nudges | Post-trip save prompt, repeat-item detection, new member onboarding. Roadmap item 10. | M |
| G9 | Auto-Generated "Your Regulars" List | System-maintained saved list from purchase frequency. Roadmap item 11. | M |
| G10 | AI cost tracking per model/provider | Multi-provider system needs cost visibility. Log tokens, model, provider per call. | M |
| G11 | R2 receipt image storage | Store receipt images in Cloudflare R2 instead of BLOBs. Keys configured. | M |
| G12 | Brand portal fake waitlist fix | ForBrands.tsx form POSTs nothing. Wire to campaign-lead.mts. | S |
| G13 | Department classification improvements | Too many items going to "Other" category. User feedback. | M |
| G14 | Quantity on list view | User feedback: show quantity inline on list items. | S |
| G15 | Group shopping chat notifications | Send list link to household group chat on updates. | L |
| G16 | Go module rename thriftly → groflo | Internal identifier sweep. Phase 5. | S |
| G24 | pgcompat.go unit test coverage | Subtle cases (placeholder counting in string literals, negative datetime offsets, multi-column ON CONFLICT). Round-trip SQLite→PG conversions. | S |
| G25 | Visual regression suite | Playwright `toHaveScreenshot()` baselines for 3 marketing pages + 5 consumer screens. Catches silent layout regressions like the whitespace bug. | M |
| G26 | Brand consistency lint | `pre-commit` hook or `npm run lint:vocab` that fails on user-facing strings containing forbidden vocabulary (`AI assistant`, `chatbot`, `bot`, `Thriftly`, `thrift.ly`) outside test files. | S |
| G27 | Comprehensive idempotency audit | Top-5-Damage-Risks #1. Every state-mutating handler needs dedup guard verified with negative-path test. PG-migration audit only covered the regression surface. | L |
| G31 | Household "who claimed what" indicator | James persona: no `claimed_by` badge on ItemRow. Duplicate-prevention narrative weakened. Show faint name badge when `claimed_by_user_id ≠ NULL`. | S |
| G33 | Deal detail partial-fetch error state | Brand portal shows perpetual "Loading performance data…" when `/brand/deal-performance` or `/brand/optimize` fails silently. Show recoverable error banner instead. | S |
| G34 | Deal save success toast | Budget/discount edits silently refresh with no confirmation feedback. Tamika: "Did I save that?" Add 2s success toast before refetch. | S |
| REB-10 | fully_free accepts reserve budget, so a deal cannot take more accepts than it can pay | Re-scored T1 -> T2: an appendix finding (unverified by the review, confirmed by the planner), and no client can complete a fully_free rebate today. Also waits on the receipt_grace_days decision. | M |
| HYG-10 | Digest is tested for exactly-once and never mails a brand-new account; Stripe client timeout | The SendGrid half shipped as PLT-10 in L24 (2026-12-04): a 15 s client timeout and a URL tests can override. Left: the digest send-once tests, a SendGrid stub for the digest tests in `brand_portal_test.go` (Bugs), and a Stripe client timeout. | S |
| HYG-12 | Gemini and OpenAI fallbacks actually receive images | T2 AI fallback lane (with HYG-13 and LST-13 steps 2 and 4). | M |
| HYG-13 | AI fallback only on transient provider failures, never on a refusal or a 4xx caused by the request | T2 AI fallback lane. | M |
| HYG-14 | Fence stored list text in Penny's prompts and make the user_input boundary un-reformable | Mostly delivered by PLT-6 in L15 (list data fenced in the receipt and command prompts, sanitizeAIInput made un-reformable). What is left (LST-14: other prompts that carry stored household text) follows. | S |
| LST-14 | Stored household text is fenced and escaped before it reaches Penny's prompt | See HYG-14. | S |
| HYG-16 | DAU, WAU and MAU count days a user was actually active, not session lifetime | T2 metrics; next in the schema.go chain after L25. | M |
| LST-8 | Clear list stashes exactly what it deletes, and a repeat clear or undo cannot destroy or duplicate it | T2, hard, 240 lines in handlers_list.go and handlers_parse_commands.go; would not fit L26 or L28. | L |
| FE-6 | Invite sheet QR encodes the household join link, minted once per sheet | T2; next in the App.tsx chain. | S |
| FE-19 | Item sheet reads claim and urgent from the list, so a failed change does not look saved | T2; next in the App.tsx chain. | S |
| OPS-11 | Marketing forms stop reporting false success (early-access email, campaign lead) | T2 marketing (no host attached today). | S |
| OPS-12 | SECURITY.md tells the truth: real secret names, real rate limits, no audit_log, no pre-commit hook | Docs only; the end-of-run docs sweep will touch SECURITY.md for merged changes first. | S |
| OPS-13 | Stale docs that contradict owner decisions: MUST_HAVES override header, SMS design decision, DEPLOYMENT build facts | Docs only. Its MUST_HAVES.md part ships with BRN-2 in L10. | S |
| OPS-14 | Marketing home and footer stop selling texting, phone sign-up and the retired contact card | T2 marketing (no host attached today). Edits Home.tsx after OPS-6 and OPS-11. | S |
| BRN-13 | Brand portal: real sign-in errors, session expiry returns to login, deal edits refresh and report failures | T2; the brand portal has no host attached, and it adds a test runner and changes a lockfile. | M |
| G46 | Brand-by-chat misroute (FE-15) and name-question misroute (FE-14) | Panel HOLD (2026-12-02) on both, and L31 merged without them. Each fix as written removes a feature with a defect inside it (typing a brand; answering Penny's name question). Andy decides; the panel's conditions are in the lane record. | M |
| G48 | Follow-ups from merged lanes (2026-12-02 to 2026-12-04) | See "Follow-ups from the 2026-12-02 remediation run" below. | L |
| G35 | Wire revenue events to timpager | **Moot 2026-10-03: the Timpager integration and `pushRevenueEvent` were removed.** Whether and how Groflo revenue reaches Rally is an open decision for Andy. Original note:  `pushRevenueEvent` has zero callers, so no Groflo revenue reaches timpager's revenue-events API and the 30% community share (removed by owner decision 2026-11-05) had nothing to compute from. Call it after rebate verify and after a brand deposit is credited, outside the wallet transaction, with the mandated `pennyai_{eventType}_{sourceRef}_{date}` key. The helper itself is correct and now tested (auth header, 409-as-idempotent-success, retry cap) — what is missing is the call site. Feature, not a bugfix. | M |

## P3 — Future

| # | What | Why | Size |
|---|------|-----|------|
| G17 | Brand testimonial compliance | ForBrands.tsx testimonials may be composites. Get consent or add disclosure. | S |
| G18 | Supabase migration for marketing site | Run 002_campaign_leads.sql before deploy. | S |
| G19 | Circuit breaker for external services | Claude/Twilio/SendGrid down → fail fast. Timpager (separate repo) has B116 for same. | M |
| G20 | Kroger MCP integration | Product images, correct logos, SKU-level data. | L |
| G21 | Spanish language MVP | Multi-lingual Penny. CST solidarity principle. | L |
| HYG-11 | Background goroutines recover from panics instead of killing the server | T3. Touches six files owned by other lanes; run after them. | M |
| HYG-17 | POST /api/ab/event: allow only the test's key metric, clamp the value, one row per user per event, rate limit | T3. | S |
| BRN-14 | Billing shows the server's total spent and a fresh balance | T2; depends on BRN-13, and its "total spent" is zero until REB-13 is decided. | S |
| SIM-3 | Delete orphan and voided docs (11 files, about 4,150 lines); fix the one comment that cites them | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-4 | Frontend: delete dead style keys, an unused ref and 13 needless exports | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-5 | Go: delete declarations nothing references, the comment-only main.go, and move a test-only helper out of the binary | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-6 | Go: drop three ignored parameters, the dead LOGODEV_SECRET plumbing and the discarded join in GetSession | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-7 | Learning job: one pure shoppingRole function (removes a dead branch) and the builtin min in place of clampConfidence | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-8 | Tests: delete four byte-for-byte duplicate tests | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-9 | Move four March-2026 design snapshots to docs/archive and repoint the 12 references | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-10 | GROFLO_REBRAND_SPRINT.md: remove the phases voided by the 2026-10 owner decisions | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-11 | Frontend: one home for the list and sheet styles (remove App.tsx's second listStyles and the style props) | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |
| SIM-12 | Safety-net test for the async command path (X-Async: 1), which has no coverage | T4 simplification, to run after every fix lane has merged (lane cap of 32 reached). | S |

## Bugs (Open)

| # | What | Why | Size |
|---|------|-----|------|
| B-R1 | "family" in shipped copy | Vocabulary violation; say "household". `useChatState.ts:420` "Want your family on this list too?"; `App.tsx:1556-1557` "Want your family on this list too? It only takes a sec." and "Families that share lists..."; `OnboardingOverlay.tsx:22` "Invite your family so everyone stays in sync"; `ShareScreen.tsx:134` "keeps the whole family in sync"; `ShareScreen.tsx:252` "Invite your family to this list". Copy change: panel. | S |
| B-R2 | Clear-all counts go stale | `useChatState.ts:213` and `:219` build the "Clear entire list (N items)" and "Yes, clear all N items" buttons from the count when Penny asked. A tap later sends clear-all, which also deletes items a housemate added meanwhile. Clear by the ids shown, or have the server refuse when the list changed. | S |
| B-R3 | Inbound email text is uncapped and logged in full | `handlers_webhook.go` logs `[email] incoming from %s: %q` with the whole email text, and the text has no length cap below the 10 MB body limit (`POST /api/list/parse` stops at 8,000 characters). Log the length only and apply the same cap. The parse fast path and full path (`handlers_parse_commands.go`) still log the user's text too. | S |
| B-R4 | Brand digest tests can reach SendGrid | The digest tests in `brand_portal_test.go` (about lines 1092 and 1167) set `SendGridAPIKey` with no stub for `sendGridURL`, so a run sends a real request with a fake key (a reviewer's run got 401; nothing was sent). Point `sendGridURL` at a local server in those tests. | S |
| B-R5 | fully_free `max_rebate_cents` is uncapped | `createBrandDeal` caps the discount at $100.00 but not `max_rebate_cents` when a brand also sends a non-zero discount, and does not check that the budget covers one rebate plus the platform fee. Cap the rebate and require budget >= rebate + fee. | S |
| B-R6 | CI pinned to Ubuntu 24.04 | On 2026-12-05 GitHub moved `ubuntu-latest` to 26.04. Playwright has no Chromium build for it, and `TestUptimeCheck_AgainstARealCurl` failed there too (cause not captured). CI and the uptime monitor now run on `ubuntu-24.04`. Before that image retires: upgrade Playwright, rerun the uptime test on 26.04, and fix `scripts/uptime-check.sh` if its curl behaves differently. | S |

## Follow-ups from go-live review 2026-10-03

Raw follow-ups from the go-live review. Not yet triaged into P0-P3.

- Built frontend assets in `static/` are committed to git and go stale (the Dockerfile rebuilds them). Decide whether to untrack them.
- `frontend/index.html` `og:url` and `NavMenu` (`frontend/src/components/NavMenu.tsx`) still point at `app.groflo.io` and `brands.groflo.io`.
- The brand portal and the marketing site have no host: `app.groflo.io`, `brands.groflo.io`, `penny.rallytasks.com` and `groflo.io` are not attached to any service.
- `sessions.role` always stores `'user'`, so `auth_method` reads back as "user".
- ~~The inbound webhook signature check (`handlers_webhook.go`) is skipped when `WEBHOOK_BASE_URL` is empty.~~ Fixed 2026-12-02: the secret is required on every request.
- Go module is still named `thriftly` (see G16).
- `currentUserId` is typed as a number in the frontend, but user ids are UUID strings.
- Clerk bot protection loads from `challenges.cloudflare.com`, which is not in the CSP.
- Decide the branch and promotion model. Railway deploys `main`; the documented `main` → `staging` → `production` model no longer matches.
- ~~`.github/workflows/uptime.yml` still checks `https://app.thrift.ly/health`.~~ Stale: it already checked `https://groflo.rallytasks.com/health`; rewritten 2026-12-02 (OPS-2).

## Follow-ups from the 2026-12-02 remediation run

Raised by the lanes that merged. Not yet triaged into P0-P3.

- **Money and swaps.** `decline_swap` stores a client-supplied item and deal id with no offer check, outside a transaction, ignoring errors (REB-D7). `verifySwapPurchases` is check-then-insert and matches by substring, so an empty `offer_brand` or `offer_product` matches every line, one line can prove several rebates, an old receipt can prove a new swap, and two accounts can use one paper receipt (with REB-6). One verified claim unlocks every pending rebate on the same swap event; `swap_rebates` has no unique index on `swap_event_id`. `checkDealsForItems` ignores an error from the `offered` INSERT. The one-per-household fully_free gate can be bypassed by leaving the household (record the household on the accepted event). Seeded demo rows paused or exhausted at boot get no stamp, so a later admin reactivation is paused again on the next boot; swaps accepted against demo deals can still be verified by receipt (`handlers_receipt.go:228`). `TestFullyFree_BudgetExhaustedOnVerify` is vacuous for user-2. `admin_test.go:435` comment says seed data comes from `initDB`. The admin 409 shows "Failed to mark as paid"; `Payout` type in `admin/types.ts` lacks `rebate_ids` and types `user_id` as a number. `rebates_pending_cents` still sums unproven rows.
- **Allergens.** The synonym map is one-directional and misses common forms ('tree-nuts', 'soybeans', 'soya', 'lactose', 'seafood', 'crustaceans', 'celiac'). `handlers_dietary.go` accepts empty allergens. `getHouseholdAllergens` hides read errors, so offer and accept cannot fail closed on a bad read.
- **Points.** Sock-puppet farming: each fresh account still earns its one referrer 10 points (PTS-7). `settings_test.go:970` comment still says "referral_points convert to a $10 Venmo payout". `handleInvite` creates a solo household before its rate-limit check. A solo user can no longer revoke invites or share links by leaving; consider an explicit revoke.
- **Brand portal.** Register is check-then-insert (a race gives 500, not 409) and writes three tables without a transaction; founding-badge count is check-then-act. Category report and competitive-position aggregates still count pending, rejected and paused deals. `POST /brand/subscription` has no rate limit. Brand feedback's hourly cap is check-then-act, and open registration allows 10 GitHub issues an hour per account. `brandDepositLimiter` is never pruned. `handleBrandExport` swallows query and scan errors after the header. `getClientIP` trusts the leftmost `X-Forwarded-For` (HYG-D7).
- **Inbound email and AI.** `inbound_emails` is never pruned; store a SHA-256 of the Message-ID as the key; include image digests in the fallback hash. Emails over the hourly cap are dropped without telling the sender. `users.email` is not unique. Learning context and saved-lists context reach the system prompt unfenced (LST-14). The email text has no length cap below 10 MB (B-R3).
- **Places and avatars.** No global daily cap or cache for Google Places.
- **Lists and sharing.** No job moves an expired or exhausted deal off `active`; informational counts of active deals ignore `ends_at` and budget (`handlers_brand.go:387`, `handlers_brand_digest.go:136`, `metrics_jobs.go`). The 8-second "Try again" nudge can resend a command still running. `App.tsx` toasts "Could not create share link" for every failure, hiding the new 429 sentence. `SharedListScreen.tsx` says links last 48 hours; the server gives 7 days. `shared_links.view_count` would count a post-sign-in refetch. `POST /api/saved-lists/{id}/share` has no rate limit. Saved-list merge is not atomic and has no rate limit; toggle, urgent, claim and edit have no per-user rate limit; the legacy no-body claim is check-then-act. Shared add-to-list and copy paths are not bounded. The `saved_lists_test.go` long-name comment is stale.
- **Frontend.** Receipts screen shows nothing while a photo is read (needs copy and a panel). ~~`_setSseEpoch` must become `setSseEpoch` when FE-5 lands.~~ Done with L19. Stream retries at 30 s while a session is expired. Reconnect on the browser's `online` event. A new receipt resets an open receipt-detail view. Sign-in consent paragraph is still at opacity 0.7. Long unbroken tokens overflow the receipt line list at 375px. `openReceipt` and AdminScreen period changes have stale-response races. GET `/api/saved-lists` sends no `updated_at`. The receipt review card is unreachable against the current server (decide dormant or change the server).
- **Ops and CI.** Pin actions to commit SHAs. Add `static-brand/` to `.gitignore`. If the first e2e runs time out or lack `createdb`, raise the webServer timeout or install `postgresql-client`. Auto-redeploy has no cooldown.
- **Marketing.** Texting copy remains in `Home.tsx` (66, 256-263, 480, 724) and `Footer.tsx:13` (OPS-14). Google Analytics is not named in the mirrored Privacy provider list. `FeedbackWidget` is mounted but admits nobody; do not attach a host while it is. The stale untracked `marketing/dist` bundle holds the old numbers.
- **Final lanes (L12, L19, L24, L27 to L32, merged 2026-12-04).**
  - *Chat and toasts (L31, L28).* Some toasts still show the server's text: `App.tsx:2250`, `HelpScreen.tsx:45`, `ProfileScreen.tsx:87`, `useSwapState.ts:143`, and the join prompt's refusal (`JoinPrompt.tsx:128`). The chat's Try again button puts the text back and sends again after 100 ms with no in-flight guard, so a double tap sends twice. A message over 8,000 characters gets the generic "I couldn't do that. Try again?" instead of the server's "That message is too long. Send it in smaller parts.", and Try again resends the same text.
  - *Brand portal (L12).* The portal ignores error responses from deal create and edit, so a refused edit looks saved. A brand can resume a deal an admin paused (resume needs only `paused` plus an approved review); admin pause needs its own status if it should stick.
  - *Admin metrics (L32).* The category-alert insert is atomic but not serialised across instances; add an advisory lock before running more than one instance. `CohortsTab` renders "Wk NaN/NaN" for the new `IYYY-"W"IW` label: it passes the label to `new Date()`. Some test fixtures still write the `phone` column.
  - *Database (L27).* Audit other handlers for the HYG-5 pattern: a pooled `s.db` call made while the same request holds an open transaction can deadlock a full pool.
  - *Trips (L30).* Finding or creating "My Groceries" is two client requests; two devices finishing at once can make two lists. Move find-or-create to the server, atomically.
  - *Limiters (L24, L12, L32).* `brandDealWriteLimiter`, `bugReportLimiter` and `abResolveLimiter` are never pruned, like `brandDepositLimiter`.

## Shipped

| # | What | When |
|---|------|------|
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
| — | Trip Planner | Convenience-driven, not coordination-driven. Doesn't pass Gate 2. |
| — | Department Placement (CPM ads) | Highest trust risk. Erodes Penny's value proposition. |
| — | Dark mode | Doesn't pass Gates 2/3. |
