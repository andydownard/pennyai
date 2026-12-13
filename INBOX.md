# Inbox

Raw ideas, observations, and notes. Not yet triaged.

---

## 2026-12-05 — Decisions for Andy (backlog batch of 2026-12-05)

Shipped behaviour is in BACKLOG.md (Shipped, and the 2026-12-05 follow-ups), DESIGN_SPEC.md, SECURITY.md and TECH_DESIGN_PENNY_SWAPS.md section 12.

Andy answered every question below on 2026-12-05; the second batch of lanes (Y1 to Y15) shipped the answers. Those lanes raised two new questions for Andy, listed in BACKLOG.md (Follow-ups from the 2026-12-05 batch): what to do with stranded pending fully_free rebates, and whether a receipt must postdate the swap accept.

### Decided (Andy, 2026-12-05)

- **G28 undo window.** _Decided 2026-12-05:_ 5 seconds (`UNDO_WINDOW_MS`, Y1).
- **House emoji.** _Decided 2026-12-05:_ keep the house (🏠) on the onboarding "Shop together" step.
- **checked_by column.** _Decided 2026-12-05:_ add it. `list_items.checked_by` and `checked_at` shipped with Y2; how to show the checker waits on a panel.
- **G32 reservation.** _Decided 2026-12-05:_ a fully_free accept reserves the budget for 24 hours (Y3; TECH_DESIGN_PENNY_SWAPS.md 12.8).
- **AI fallback on billing or key errors.** _Decided 2026-12-05:_ billing, key and model errors fall back to the next provider (Y4; SECURITY.md).
- **Over-cap email.** _Decided 2026-12-05:_ tell the sender. Andy added that a real email should not hit the cap at all, so the text is cleaned of reply history, quoted lines and signatures before the cap applies; text still over it is cut, the first part is processed, and Penny sends one reply (Y5; SECURITY.md).
- **Late receipt, budget left.** _Decided 2026-12-05:_ a receipt that arrives after the 24-hour hold lapsed is paid from free budget (Y3, Y14).
- **Late receipt, no budget left.** _Decided 2026-12-05:_ the rebate ends, and Earnings tells the shopper the swap ended and to send the receipt within 24 hours next time (Y14).
- **Budget cuts.** _Decided 2026-12-05:_ a budget is never cut below spent plus reserved. A raise or an unchanged budget always passes, so the rule forbids only a cut (Y14).

## 2026-12-03 — Decisions for Andy (review remediation run of 2026-12-02)

Owner questions from the remediation plan, word for word, then questions the lanes raised. Defaults already shipped are fail-closed and reversible. Shipped behaviour is documented in SECURITY.md, DEPLOYMENT.md, DESIGN_SPEC.md and TECH_DESIGN_PENNY_SWAPS.md section 12; operator actions are in DEPLOYMENT.md.

**Update 2026-12-04:** every lane of the run has merged, including L12, L19, L24 and L27 to L32. The earlier blocker is settled: FE-25 shipped with L19, so LST-4 step 4 has its client half (BACKLOG G36, Shipped).

### Decisions shipped with a fail-closed default

- HYG-1 (L03): Default: demo deals are never seeded on Railway and the 8 seeded rows are paused once on the next boot (reversible from the admin deal controls). Andy decides: (a) whether any of the 8 is a real brand agreement that should be reactivated, (b) what to do with rebates and credits users already accrued against them (money planner's area), (c) whether the rows should later be marked deleted.
- BRN-3 (L04): Default: the export carries no per-shopper identifier at all. Andy decides whether brands should get a per-brand pseudonym (HMAC of brand id + user id) for repeat-shopper analysis; that needs a privacy-copy check first.
- REB-11 (L06): Default: a household with any declared allergen is never offered a deal whose allergen notes are blank, and matching covers plurals and a fixed synonym list. Andy decides whether blank notes should block (and whether brands must fill the field before approval, which the brand planner's deal-edit findings touch), and who owns the synonym list.
- PTS-2 (L07): Default: redemption is OFF (503, no points taken) until Andy sets REFERRAL_REDEEM_ENABLED=1. Andy decides: whether points convert to money at all, the payout method and how a payee is collected without a phone number, who fulfils pending redemptions, and the final wording of both messages (see PTS-7).
- PTS-3 (L07): Default: a referral code credits only when the claimer's account is at most 7 days old, has never been referred or invited before, and did not itself refer the referrer. Andy decides the window and whether credit should wait for an activation event (first trip, N items) instead of sign-up.
- REB-9 (L08): Default: the admin payout queue shows a normal swap rebate only when the shopper's receipt verified the purchase and 30 days have passed since verification (the hold the code already records). Andy decides the payout rule for non-fully_free swaps: this default, pay on accept as today, or a different hold length.
- REB-5 (L09): Default: a fully_free rebate is verified only when the shopper's own scanned receipt produced a server-side verified claim for that swap, and the amount is the server-extracted line price capped at max_rebate_cents; the client's price and image are ignored. Andy decides what counts as proof of purchase for money to move: this default, a UPC match (the receipt extractor does not read UPCs today), or manual review of each rebate before it is payable.
- BRN-4 (L10): Default: premium can only be granted out of band (DB row by the owner). Andy decides the price and the grant path (Stripe subscription or an admin toggle).
- BRN-6 (L10): Default: brands see competitors' live deals by name, as shoppers do. Andy decides whether the endpoint should return aggregates only (no brand names, minimum bucket size) to match the 'anonymized' wording in the portal.
- BRN-8 (L11): Default: Groflo sends the weekly recap only to brand accounts that have at least one admin-approved deal, and never in the first 7 days. _(Built in PR 158, FIX_LIST 19: email verification with a POST confirm button, Resend email, verified-only recaps, and a signed one-click unsubscribe; see SECURITY.md.)_ Andy decides: (1) whether brand accounts created before verification existed, which are all marked verified, should be reset to unverified and sent a confirm email; (2) whether registration stays open.
- BRN-9 (L12): Defaults: (a) any edit to discount, why_bullets or allergen_notes on an approved deal takes it offline until re-approved; (b) a budget must be positive and at least one discount, no unlimited budgets; (c) discount is capped at 100 dollars; (d) brands cannot set the platform fee below 1 dollar. Andy decides whether discount increases may skip review, the real caps (today $100.00 discount, $1,000,000.00 budget, $1.00 minimum fee), and whether admin-paused deals need their own status (today an admin has no pause action, and a brand can resume any paused deal whose review is approved; admin delete and reject are final for the brand). _(Shipped 2026-12-04 with L12.)_
- PLT-2 (L13): Default shipped: accept inbound email only with aligned DKIM pass, or SPF pass with an envelope sender on the From domain; everything else is dropped. Andy decides whether to loosen this (for example SPF pass alone), keep it, or replace From-based identity with a per-user secret inbound address.
- LST-4 (L17): Default: a list share link is read-only for the public; the household invite code is shown only to a signed-in viewer, one live invite is reused per sharer, and share links are capped at 30 a day. Andy decides whether a list share link should carry a household invitation at all.
- OPS-2 (L21): Default: 403 from Cloudflare = unknown (job green with a warning), auto-redeploy off unless UPTIME_AUTO_REDEPLOY=true, comments at most every 6 hours. Andy decides: (a) add a Cloudflare WAF skip rule for /health keyed on the X-Uptime-Token header and set the UPTIME_BYPASS_TOKEN secret, or move the check to a monitor Cloudflare allows; (b) whether auto-redeploy should ever be on; (c) close the stale downtime issues by hand now or let the recovery step do it.
- OPS-3 (L22): Default text above (no payout method named, Stripe described as the brand-payment processor, Effective date bumped to the merge date). Andy decides: the real payout method and timing to state, whether counsel reviews, and whether section 11's notice of a material change must be sent before this takes effect.
- OPS-9 (L22): Default: retire with 410 and strip the numbers; the widget stays mounted. Andy decides whether to unmount it (question in the deferred list).
- OPS-10 (L22): Default: the marketing pages mirror the app's pages verbatim. Andy decides whether the marketing site should instead link to the app's /privacy and /terms, and approves the text.
- LST-10 (L27): Default: loading a saved or shared list never raises the quantity of an item already on the list. This changes merge-versus-keep behaviour that HYG-D4 and LST-D1 call an owner decision; the panel ruled GO WITH CONDITIONS. If Andy says loads should add up: revert steps 1 and 2 (`ensureListItem` in the load paths) and their tests, and keep step 3 (the overwrite reads the saved items before it clears the list). _(Shipped 2026-12-04 with L27.)_
- LST-9 (L28): Default: on parser failure only a single short plain item (60 bytes at most) is added; anything else changes nothing, and Penny says "I couldn't do that just now. Your list is unchanged. Please try again in a minute." Text over 8,000 characters is refused with "That message is too long. Send it in smaller parts." The panel (GO WITH CONDITIONS) set the 8,000-character cap and both strings. Andy confirms the cap and the strings. _(Shipped 2026-12-04 with L28; since W8, 2026-12-05, Penny says the too-long sentence in the chat.)_
- FE-9 (L30): Proposed default: a store pill is a view switch only (aisle order); it never writes. Andy decides whether a pill should instead be an explicit, labelled 'Add Costco list' action with a confirm. _(Panel HOLD: L30 merged without FE-9, so a pill tap still loads the saved list. Since L27 a repeat load no longer raises quantities, so it no longer doubles the list.)_
- FE-12 (L30): Default: no first-trip celebration (truthful); the summary always says "Nice work!". Andy decides whether to have the server record trip completion and return an is_first flag (a new server field; it would need its own idempotency key). _(Shipped 2026-12-04 with L30.)_
- FE-14 (L31): Proposed default: free text is never read as a name; the name is set on Profile via the button. Andy decides whether the server parser should get a 'name' intent so a typed name works again (server-side, with the backend owning the classification). _(Panel HOLD: L31 merged without FE-14 and FE-15; today's behaviour is unchanged.)_
- PTS-1 (L05), from LST-5: one join award per joiner for life, first inviter only, 10 points. Andy decides whether a household join earns points at all.
- PLT-6 (L15), from HYG-6: a receipt verdict that is missing, malformed or under 0.5 confidence rejects the receipt. _(Since W2, 2026-12-05, a missing or malformed verdict is `receipt_unverified` with the generic failure reply; only `authentic: false` or low confidence is a forgery.)_

### Owner decisions and panel

- **REB-13** (Decide how brands are charged for accepted swaps: brand_balance is never debited and no spend row is ever written). Question for Andy: How are brands charged for accepted swaps? (1) What does a brand pay per swap: the shopper discount, a flat fee ($1.50? +$1.00 receipt-verified? founding price?), or both. (2) Is the charge taken at accept or only at verified purchase. (3) Is a deal with too little balance refused, paused, or allowed to run on credit. (4) What happens to rebates already accrued on unfunded deals.
- **BRN-12** (Accepted swaps debit brand_balance and write a spend ledger row in the same transaction). Question for Andy: Same question as REB-13. If you accept the BRN-12 default (charge the discount at accept, refuse unfunded brand-owned deals), say so and it becomes one lane in the next run.
- **PTS-7** (Owner decision: what Share & Earn points are worth, how they are paid, and when they are earned). Question for Andy: Are Share & Earn points money? If yes: what is a point worth, how is a payee collected and paid without a phone number, who fulfils redemptions, when is a referral point earned (sign-up or first real activity), what caps apply, and what happens to redemptions already pending?
- **OPS-7** (Delete receipt originals after 30 days, as the Privacy Policy promises). Question for Andy: The Privacy Policy says receipt originals are deleted within 30 days and nothing deletes them. Choose one: (a) build the purge job as promised (and should it wait until the rebate is issued or the hold has passed?), or (b) keep originals longer for payout disputes and change the Privacy sentence instead.
- **OPS-8** (Legal pages: processors actually used, account deletion process, and 'AI assistant' wording). Question for Andy: (1) Which processors are live in production and must be listed in the Privacy Policy (Gemini, OpenAI, Sentry, Google Places, logo.dev)? (2) Do account deletion and export stay a manual email process? _(Answered by build requirement 6, 2026-12-13: both are in the app, Settings, Your data; the Privacy Policy and Terms say so, and email stays for anyone who cannot sign in.)_ (3) May the legal pages say "AI assistant" despite the vocabulary rule?
- **FE-22** (Copy sweep: Help and Penny point at controls that exist; household, never family; no 'AI'). Question for Andy: Panel: approve the replacement strings (Help text that points at controls that exist; household, never family; no "AI"), and rule on "Cart" in a Penny quote.
- **OPS-9 (unmount)** (Marketing feedback widget: unmount it from every marketing page?). Question for Andy: May L22 unmount the marketing FeedbackWidget (Layout.tsx) now that its function answers 410? Yes: it is unmounted and the component file stays. No: it stays on the page as a control that admits nobody until it is rebuilt behind real sign-in.
- **LST-10 (default)** (Loading a saved list onto a list that already has the item: add to the quantity, or leave it?). Question for Andy: When a saved or shared list is loaded and an item is already on the shopping list, should its quantity stay (shipped with L27 on 2026-12-04; loading twice no longer doubles everything; `TestSavedListLoad_TwiceKeepsQuantities` asserts it) or add up (the old behaviour)? And should typing the same item twice keep adding 1 (it still does)?
- **FE-4 (server half)** (Should `POST /api/join` itself refuse to move someone out of a shared household without consent?). Question for Andy: L19 shipped the client prompt only. The server still moves anyone who posts a valid code, and when the prompt cannot read the settings it shows no leave warning. Build the server guard (409 `needs_confirm` unless `confirm_leave: true`, with a backward-compatibility test for old clients), or leave the consent on the client? (BACKLOG.md, P1.)
- **L12 caps and re-review** (Brand deal money and review rules). Question for Andy: Are $100.00 per discount, $1,000,000.00 per budget and a $1.00 minimum fee the real caps? Should a discount increase on a live deal skip review (today any change to discount, why bullets or allergen notes takes the deal offline until approved)? _(fully_free `max_rebate_cents` is capped at $100.00 and the budget must cover one rebate plus the fee since W5, 2026-12-05.)_
- **L28 cap and strings** (Long messages and failed parses). Question for Andy: Confirm the 8,000-character cap on a chat message, and the sentences "That message is too long. Send it in smaller parts." and "I couldn't do that just now. Your list is unchanged. Please try again in a minute."
- **BRN-10 (lockout)** (Brand login lockout can be used against a brand). Question for Andy: Before the brand portal gets a host: keep the 15-minute per-account lockout, or replace it with a delay or a reset-by-email flow?

### Panel holds (not built; their lanes merged without them)

- **FE-9** (HOLD, 2026-12-02): store pills load a saved list on every tap. Since L27 a repeat load no longer raises quantities, so the list no longer doubles, but a tap still adds items to the shared list with no confirm. Pill as a view switch only, or an explicit "Add Costco list" action with a confirm?
- **FE-12** (shipped default, question open): no trip is called the first. Should the server record trips and return an `is_first` flag so the first trip can be celebrated truthfully?
- **FE-15** (HOLD): typing while a brand prompt is open saves the text as a brand. Keep typed brands (and fix the misroute some other way), or remove brand-by-chat and change the "Or type a brand name…" placeholder?
- **FE-14** (HOLD): the answer to "what should I call you?" is read from free text by a client word list. Give the server parser a 'name' intent, or drop the typed answer?

### Questions the lanes raised

- **Earnings copy.** "Paid monthly by Venmo." (`EarningsScreen.tsx`, DESIGN_SPEC.md) and "Earn points for every friend who joins" (`ShareScreen.tsx`) contradict the redemption pause and the Terms, which name no payout method. What should they say? Does the screen header "Savings" or the Terms' "Earnings" name the screen?
- **Points.** Whether a household join should earn points at all (default: 10 points, first inviter, once per joiner). The 7-day claim window, and whether credit should wait for an activation event. The final wording of "Redeeming points is paused. Your points are safe." and "100 points redeemed." Whether to honour or refund existing `redemptions` rows (each was told $10 would be sent).
- **Demo deals.** Is any of the 8 paused demo deals a real agreement? What happens to rebates and credits accrued against them? Should the rows later be marked deleted?
- **Allergens.** Keep blocking deals with blank allergen notes for allergic households? Must brands fill allergen notes before approval? Who owns the synonym list, and should allergens be a fixed vocabulary at input?
- **Payouts.** The payout rule for swaps that are not fully_free (default: verified receipt claim plus 30-day hold). Proof of purchase for fully_free (default: the shopper's own scanned receipt; alternatives: UPC match, manual review).
- **Brand export.** Should brands get a per-brand pseudonym (HMAC of brand id and user id) for repeat-shopper analysis? Needs a privacy-copy check.
- **Brand portal.** Premium price and grant path. Whether category intel returns aggregates only. Whether pre-verification brand accounts are re-verified (verification and signed unsubscribe are built); whether registration stays open; the login lockout before the portal gets a host.
- **Inbound email sender rule.** Keep aligned DKIM or SPF with an aligned envelope, loosen it (SPF pass alone), or move to a per-user secret inbound address?
- **Share links.** Should a list share link carry a household invitation at all? A solo user can no longer revoke invites or share links by leaving; is an explicit revoke wanted?
- **Uptime.** (a) Cloudflare WAF skip rule for /health plus `UPTIME_BYPASS_TOKEN`, or another monitor; (b) auto-redeploy ever on; (c) close stale `downtime` issues by hand or let the recovery step do it. Make `frontend-brand` and `e2e` required checks?
- **Legal and marketing.** Approve the mirrored legal text and "Share Groflo with your friends." Set the Effective date to the day the change reaches main (`legalEffectiveDate` in `handlers_admin.go` and two literals in marketing `Privacy.tsx` and `Terms.tsx`). Does the change trigger the material-change notice in Privacy section 11 and Terms section 12, and does counsel review it first? Sign off for or against unmounting the marketing FeedbackWidget. Review `feedback_requests` rows for access by holders of the two old numbers, and decide whether git history needs scrubbing.
- **Panel rule.** Adopt the conflicting-conditions rule now written in PANEL_GOVERNANCE.md (the panel that owns the surface decides; Customer Panel owns user-read text)?
- **Project instructions.** Proposed CLAUDE.md and AGENTS.md lines are in the PR description of the docs sweep (new env vars, mandatory `EMAIL_WEBHOOK_SECRET`, four CI jobs, test seeding). ARCHITECTURE.md, QUICKSTART.md and PENNY_PROMPT.md are linked but do not exist (OPS-D5): write them or remove the links?

---

## 2026-04-18 — QA panel sweep (brand portal + consumer app)

Panels (Customer + Product Team) audited both frontends and backend contracts. Shipped fixes committed; open items triaged below.

**Shipped this pass:**
- Backend seed bug — `ends_at` text→TIMESTAMPTZ cast (`schema.go:1641`). Was silently failing "seeding bogo deal cheerios→Magic Spoon" on every cold start.
- Brand portal rebrand — `frontend-brand/CLAUDE.md` Thriftly→Groflo, `brands.thrift.ly`→`brands.groflo.io`.
- Brand portal tap targets — `smallBtn` padding 4px→8px to clear 44px WCAG target for Nadia/Tamika.
- Brand portal form validation — `min` attrs on discount / budget / price inputs on CreateDealForm.
- Brand portal logo upload error path — `reader.onerror` handler + ref reset so user can retry.
- Brand portal empty state — warmer copy that names Groflo shoppers (was: cold "No deals yet").
- Consumer vocab drift — "group" → "household" in leave-confirm dialog (`App.tsx:2502`, `ShareScreen.tsx:267`).

**New open items (promoted to BACKLOG):**
- **G28** — Swipe-delete needs undo (P1). `ItemRow.tsx` deletes on swipe >80px with no recovery path. Undo toast preferred over confirmation modal (one-handed pattern).
- **G29** — Swap accept button needs in-flight state (P1). `SwapCard.tsx` has no disabled/loading on submit; double-tap risks duplicate swap_events on lag.
- **G30** — Penny allergen capture in onboarding (P1). Priya persona fails: no dietary field in OnboardingOverlay, so Penny has nothing to remember. Panel convene needed.
- **G31** — Household "who claimed what" indicator (P2). James persona: no `claimed_by` badge on ItemRow; duplicate-prevention narrative weakened.
- **G32** — `fully_free` deal concurrent-budget race (P1). `handlers_parse.go:62–84` skips debit for fully_free path; two concurrent accepts can both pass. Needs atomic conditional UPDATE.
- **G33** — Deal detail error state (P2). Partial fetch failures leave "Loading performance data…" spinner forever instead of showing a recoverable error banner.
- **G34** — Deal save success toast (P2). Budget/discount edits silently refresh with no confirmation.

**Observed but no fix needed:**
- Brand green `#35644F` on white measures ~6.2:1 contrast — passes WCAG AA for normal text; audit claim about sub-AA was wrong.
- `TEXT_SECONDARY=#525252` in `styles.ts` is darker than brand-source's `#6B6B6B`. Darker is more readable for Nadia; brand source should update, not the code. Noted for next brand-source sync.
- `SmsConsentModal.tsx:16` "Thriftly" reference is historical context in a code comment explaining the pre-rebrand consent migration. Keep.

---

## 2026-04-16 — Session triage output

The max-effort PG/marketing audit pass from earlier today has been triaged and the resolved items moved to BACKLOG's Shipped section. This inbox is now empty of PG-migration items. Items still open — all already promoted to BACKLOG:

- **G22** — Marketing Home.tsx body copy + alt text sweep (P1)
- **G23** — Twilio webhook redelivery dedup (P1)
- **G24** — pgcompat.go unit test coverage (P2)
- **G25** — Visual regression suite (P2)
- **G26** — Brand consistency lint (P2)
- **G27** — Comprehensive idempotency audit (P2)

Audit findings kept for posterity (LIKE sweep and outbound-dedup audit):

### LIKE pattern audit — clean
7 remaining `LIKE` patterns in production Go are either (1) internal structured-key prefix matches (`LIKE 'segment:%'`), (2) already case-normalized with `LOWER()`, or (3) already migrated to `ILIKE`. No gaps.

### Outbound message dedup — 2 P1 gaps, rest OK
**Category A (guard present, 5 sites):** `handlers_digest.go:134` (daily SMS), `handlers_social.go:307` (invite-accepted notification), `handlers_brand_digest.go:164-170` (brand weekly email), `handlers_auth.go:380,449` (magic link, password reset).

**Category B (consent/rate-limit only, low risk):** `handlers_social.go:123` (SMS invite).

**P1 gap (→ BACKLOG G23):** `handlers_webhook.go:371,377,408,470,476,494` — inbound SMS webhook replies fire without Twilio message-ID dedup. Twilio retries on timeout → duplicate SMS. Store `twilio_message_id` with UNIQUE constraint before reply.

### pgExecWithReturning — safe, no action
All 3 tables flagged in earlier audit (`auth_methods`, `savings_milestones`, `swap_propagations`) have `id SERIAL PRIMARY KEY`, and the fallback-to-Exec branch covers the edge case where `RETURNING id` fails. No active breakage. A stricter implementation that accepts a column name parameter is a low-priority refactor, not a bug.

### Branching gap
CLAUDE.md mandates `main → staging → production` with merges only. Neither `staging` nor `production` branch exists locally or on `origin`. Recommend creating them from current green main and pinning Railway's staging service to `staging`, production to `production`. Out-of-scope for this session — ops/CI work.

---
