# Current sprint

> This file is read at the start of every session. Keep it updated.

**As of 2026-12-13.** The December fix plan: the review fix list of 2026-12-12 and the build requirements for prototype version 2. Owner decisions for this plan: the $1.50 accept fee plus a rebate held from brand funds and paid only after the receipt proves the purchase; Store Mode replaces the Trip Planner; Venmo username at the first cash out; household web push only (two nudges, opt-in, off by default); one interruption at a time on Home.

## In review

| PR | Lane | What |
|---|---|---|
| #160 | receipt-verify | Receipt proof on durable trips |
| #164 | store-mode | Durable offline check-off queue and Store Mode |
| #165 | payouts | Shopper payouts to Venmo and the Balance page |
| #167 | qa-pass | QA pass at `main` |
| #169 | fix-remaining | Fix-list rows still open everywhere (25, 50, 54, and the marketing CI part of 56) |

Merged on 2026-12-13: #154 to #158, #161 to #163, #166, #168, and #159 ("Sponsored · Brand" swap card, honest savings, one interruption at a time, Trip Planner removed).

## In progress (no PR when this was written)

- Simplify: one rate limiter, shared SPA serving, dead code.
- Household web push.
- Brand campaign page.
- Account data download and delete.

## Next

Open work is in [BACKLOG.md](./BACKLOG.md). Owner questions are in [INBOX.md](./INBOX.md). Earlier sprint notes are in [docs/archive/](./docs/archive/).
