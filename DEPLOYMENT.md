# PennyAI — Deployment Guide

Step-by-step deployment flow for the PennyAI app. Follow this for every feature, bug fix, or infrastructure change.

**Related:** The Groflo marketing site is a separate repo at `../marketing-site/` with its own `DEPLOYMENT.md`.

---

## Branch Strategy

Railway project `rally`, service `pennyai`, deploys the **`main`** branch. All code reaches `main` through a PR.

**Open decision (Andy):** the earlier model was `main` → `staging` → `production`, merge-only, with a green staging healthcheck before any production merge. Railway no longer follows it. Whether to restore that model or keep deploying `main` has not been decided; do not invent a policy. See [BACKLOG.md](./BACKLOG.md).

---

## Deployment Flow

### 1. Create a Feature Branch from `main`

```bash
git checkout main
git pull origin main
git checkout -b feature/your-feature-name
```

### 2. Develop and Test Locally

```bash
# Backend tests (required — zero failures). PostgreSQL is the only test database;
# the default is postgres://localhost:5432/postgres?sslmode=disable (override with TEST_DATABASE_URL)
go test -count=1 ./...

# Same suite in parallel chunks, faster on a laptop
scripts/test-postgres.sh

# Frontend type check + build
cd frontend && npm run build

# E2E tests (creates a throwaway local Postgres database, runs with TEST_MODE=true)
cd frontend && npx playwright test
```

### 3. Commit, Push, and Open PR → `main`

```bash
git add <files>
git commit -m "feat: description of change"
git push -u origin feature/your-feature-name
gh pr create --base main --head feature/your-feature-name --title "Short description"
```

### 4. Merge into `main`

Review, then squash-merge via GitHub. CI (GitHub Actions) runs four jobs; see CI Checks below. A failing test fails its job.

### 5. Railway Deploys `main`

Railway builds the Dockerfile on every push to `main`. Then:

```bash
curl -s https://groflo.rallytasks.com/health
# Expected: {"status":"ok","frontend_ok":true,"db_ok":true,"version":"..."}
```

---

## Architecture

- **Backend:** Go 1.25, PostgreSQL (Railway-managed), single binary `thriftly`
- **Frontend:** React 18 + Vite, built into `static/`
- **Brand Portal:** Separate React app, built into `static-brand/`
- **Container:** Multi-stage Docker (Node → Go → Alpine)
- **Platform:** Railway, project `rally`, service `pennyai` (auto-deploy from `main`; `railway.toml` selects the Dockerfile builder)
- **URL:** `https://groflo.rallytasks.com`
- **Not attached to any service:** `app.groflo.io`, `brands.groflo.io`, `penny.rallytasks.com`, `groflo.io`. The marketing site therefore has no host. The brand portal is served at `https://groflo.rallytasks.com/brand/` (owner decision 2026-12-13); Stripe Checkout returns and brand email links point there.
- **Service worker** (`frontend/public/sw.js`): same-origin GET only; cross-origin requests (Clerk, image CDNs) and non-GET requests are never intercepted. Cache name `groflo-v8`: bump it whenever the caching policy changes, because activation purges every other cache. Only ok responses are cached (navigations: ok; stale-while-revalidate images: ok and basic). It also shows household nudges (`push`: the payload's `title`, or "Groflo" when unreadable) and opens the app when one is tapped (`notificationclick`: focuses an open Groflo window, else opens `/`). See Household nudges below.
- **List stream:** `GET /api/list/stream` (SSE). The frontend hook `useListStream` (`enabled`, `epoch`, `onListUpdate`, `onCommandResult`) leaves the browser's own retry alone while the stream is CONNECTING; once it is CLOSED it opens a new stream after 1 s, doubling to 30 s, one attempt at a time, and reloads the list after an error to catch up. A 401 cannot be seen on an EventSource; the next ordinary request handles it.

### Schema additions (2026-12-02)

All are additive (`CREATE TABLE IF NOT EXISTS` / `addColumnIfNotExists`) and run on boot.

| Table / column | Type | Purpose |
|---|---|---|
| `users.referred_by` | TEXT NOT NULL DEFAULT '' | Who first earned Share & Earn points for this user. `initDB` backfills it from `referrals` (earliest row) and `household_members.invited_by`. |
| `brand_deals.demo_retired_at` | TIMESTAMPTZ, nullable | Set once when a seeded demo deal is paused on boot; a stamped row is never touched again. |
| `swap_rebates.issued_at`, `swap_rebates.issued_by` | TIMESTAMPTZ; TEXT NOT NULL DEFAULT '' | When, and by which admin (`users.id`), a rebate was marked issued. |
| `inbound_emails` | `user_id TEXT REFERENCES users(id)`, `message_key TEXT`, `created_at TIMESTAMPTZ`, PK `(user_id, message_key)` | One claim per inbound email per user. Never pruned yet. |
| `list_items.version` | INTEGER NOT NULL DEFAULT 0 | Counts changes to `checked`; every write to `checked` bumps it (Build req 7, PR 164). |
| `list_item_ops` | `user_id TEXT`, `op_id TEXT`, `item_id INTEGER`, `result_version INTEGER`, `created_at TIMESTAMPTZ`, PK `(user_id, op_id)`; index on `created_at` | One row per check-off op delivered from the offline queue, with the version it committed at. Pruned after 30 days by the hourly cleanup job. |
| `households.store_name`, `households.store_set_at` | TEXT NOT NULL DEFAULT ''; TIMESTAMPTZ | The store the household last chose in Store Mode. `householdSelectedStore(db, householdID)` returns it with a matching `stores.id` (0 when none), for the trip snapshot. |
| index `idx_swap_events_item_accepted` | `swap_events(item_id) WHERE action = 'accepted'` | Serves `sponsored_brand` on every list read. |

### API contract changes (2026-12-02)

Money, swap and payout endpoints: [TECH_DESIGN_PENNY_SWAPS.md](./TECH_DESIGN_PENNY_SWAPS.md), section 12. Security-relevant endpoints (inbound email, Stripe, brand accounts, avatars, places, invites, share links, points): [SECURITY.md](./SECURITY.md). List endpoints:

- **`POST /api/list/parse` with `X-Async: 1`** answers 202 `{action: "processing"}` only while the same user has a live list stream (a housemate's stream does not count); the real ParseResponse then arrives once as the SSE event `command-result`. With no live stream for that user, the command runs in the request and returns the full ParseResponse with 201. A missing header, or any value other than `1`, is always synchronous.
- **`PATCH /api/list/{id}/toggle`, `/urgent`, `/claim`** accept an optional JSON body `{"checked": bool}`, `{"urgent": bool}` or `{"claimed": bool}`. With the key, the server sets that state, and a repeat changes nothing and records no history. Without a body (or `{}`) the old flip applies. `/urgent` and `/claim` also flip on an invalid body; **`/toggle` answers 400 for a malformed body** (not a JSON object, a field of the wrong type, or an op field without `checked`), because a retried flip undoes itself (PR 164). `claimed: false` releases only the caller's own claim. All three answer 404 for an item outside the caller's household.
- **Check-off ops from the offline queue (Build req 7, PR 164).** `PATCH /api/list/{id}/toggle` also takes `op_id` (string, at most 64 characters), `version` (the item's `check_version` the shopper saw; not the row `version` that swipe delete uses), `user_id` and `household_id` (the account and household the op was queued in). In one transaction the server locks the caller's user row (`FOR SHARE`; a leave or join holds it `FOR UPDATE`), refuses an op from another account or household with **409 `{"error", "reason": "scope"}`**, locks the item, checks that its owner is the caller or a member of the caller's household (locking that membership row), records `op_id` per user so a replay changes nothing, and refuses a version someone has moved past with **409 `{"error", "reason": "version", "item": <current item>}`**. The 200 answer is the item plus `op_version`, the version this op committed at; for a replay that is the version it committed then, not a housemate's newer one. 240 check-offs per user per minute (429). List items carry `check_version` (`list_items.version`, bumped on every change to `checked`) and `sponsored_brand` (the brand of the accepted paid swap, `""` when none).
- **`GET /auth/me`** adds `household_id` (null when the account has none). A failed account lookup answers 500 instead of a made-up household; the client drops its offline queue only when the household is confirmed to have changed.
- **`PUT /api/household/store`** `{"store_name": string}` (at most 120 characters; `""` clears) records the store the household is shopping at; Store Mode sends it on open. Idempotent; 30 per user per minute (429); 400 for a missing or overlong name.
- **`PATCH /api/list/{id}`** answers 404 and records no history for an item outside the household; 400 for a name over 200 bytes, brand over 100, size over 100 or notes over 500.
- **`POST /api/list/brand-resolve`**: 60 calls per user per hour (429 over that).
- **`POST /api/saved-lists`**: 400 for more than 500 items ("Too many items.") or a name over 200 bytes ("Name is too long"). **`POST /api/saved-lists/{id}/merge`**: 400 for more than 500 items. Both skip any item whose name is over 200 bytes.
- **Natural-language update:** an update that leaves out the department or quantity keeps the item's current values; an update naming an invalid department is ignored instead of moving the item to Other.

### Household nudges (web push, 2026-12-13)

FIX_LIST build requirement 8; owner decision: household only, opt-in, off by default, two nudges and nothing else (`household_push.go`).

- **"Someone in your household is at the store"**: sent when a member opens Store Mode. At most one per member per recipient per 2 hours, so reopening Store Mode on one trip does not nudge twice. Sent urgent, and a push service drops it after 30 minutes.
- **"Someone in your household added N items"**: list adds, grouped. A one-minute job reads `item_modifications` (`added` and `re-added`, which every add path records) on the database clock, waits until the member has added nothing for 3 minutes, and nudges each opted-in member once per 30 minutes. N is what that person has not been told yet: the items added since the last such nudge reached them (over the last 30 minutes for the first one), so adds held back by the 30 minutes go out together and none is counted twice. Only items now on the member's household list count; check-offs, edits and quantity changes do not. The job looks only at members with someone in their household who opts in.
- A nudge names no one (it shows on a lock screen) and never guesses "partner": Groflo stores no relationships.
- Each person gets a nudge once on each device that has the switch on. Right before each push, the server checks again that both still share the household and that device is still registered.

| Table | Columns | Purpose |
|---|---|---|
| `push_subscriptions` | `endpoint TEXT PK`, `user_id TEXT REFERENCES users ON DELETE CASCADE`, `p256dh`, `auth`, `registered_at` | One row per device with the switch on. Deleted when the switch is turned off, when that device signs out, and when the push service answers 404 or 410. At most 10 per user; a new one replaces the oldest. |
| `household_nudges` | PK `(kind, sender_id, recipient_id)`, `sent_at` | When a nudge of each kind from one member last reached another. The dedupe: `claimNudge` writes it in the same statement that checks both still share the household and the recipient still has a device. |

API:

- **`GET /api/household/nudges?device=`** → `{public_key, on}`: the VAPID public key, and whether the caller has a device whose endpoint has this SHA-256 (hex). The endpoint itself never travels in a URL. **`PUT`** with the browser's `PushSubscription.toJSON()` registers this device (idempotent). The endpoint must be https on a known push service (FCM, Mozilla, Apple, Windows), with a path and no fragment, else 400; keys are stored unpadded. An endpoint registered to another account answers 409, and the app then makes a fresh subscription: a device never changes hands. **`DELETE`** `{endpoint}` removes it (idempotent; another user's device is never touched). PUT and DELETE have separate allowances of 20 per user per hour, so turning on never blocks turning off. All three answer 404 while push is off.
- **`POST /api/household/at-store`** with a JSON body `{}` sends the at-store nudge. The JSON body means another site cannot fire it with a plain form post. 200 always, including while push is off; 20 per user per hour.
- **Store Mode hook (PR 164):** when Store Mode opens it should send, once and fire-and-forget, next to its `PUT /api/household/store`: `fetchAction('/api/household/at-store', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })`. The server does the deduping.
- **Sign-out** (`POST /auth/logout`, optional JSON body `{endpoint}`) removes the caller's device with that endpoint, the browser signing out, before it ends the session; the person's other devices keep their nudges (owner decision 2026-12-13). No body removes no device. If the removal fails it answers 500 and keeps the session, and the app says it could not sign out. After a sign-out the app also drops this browser's push subscription.

**Turning it on.** Set all three variables on the `pennyai` service (see Required Environment Variables). Unset means fully off: no job, no sends, the endpoints above answer 404 (at-store answers 200 and does nothing), and the switch is hidden. A partial or invalid set logs one boot warning ("Household nudges are off: ...") and stays off. Generate the key pair once, on your own machine:

```sh
openssl ecparam -name prime256v1 -genkey -noout -out vapid.pem
# VAPID_PRIVATE_KEY (43 characters, a secret)
openssl ec -in vapid.pem -outform DER 2>/dev/null | tail -c +8 | head -c 32 | base64 | tr '+/' '-_' | tr -d '=\n'; echo
# VAPID_PUBLIC_KEY (87 characters)
openssl ec -in vapid.pem -pubout -outform DER 2>/dev/null | tail -c 65 | base64 | tr '+/' '-_' | tr -d '=\n'; echo
rm vapid.pem
```

Any VAPID generator that prints base64url keys works too (for example `npx web-push generate-vapid-keys`). `VAPID_SUBJECT` is a `mailto:` address or an `https` URL where a push service can reach Groflo. Keep the same keys for good: changing them strands every device, and each person must turn Household nudges off and on again. Rotate only if the private key leaks.

---

## Build Pipeline (Docker)

```
Stage 1:  Node 20 → npm ci → npm run build → /app/static (consumer frontend; `VITE_*` values arrive as Docker build args)
Stage 1b: Node 20 → npm ci → npm run build → /app/static-brand (brand portal)
Stage 2:  Go 1.25 → go build -o thriftly
Stage 3:  Alpine 3.20 → runs the server binary directly
```

The build validates frontend output — checks for `index.html`, JS bundles, and all asset references.

---

## CI Checks (GitHub Actions)

Runs on push to `main` and PRs to `main`:

| Job | What it runs | Requirement |
|-----|--------------|-------------|
| Go (`test`) | `go test -count=1 -race -timeout 20m ./...` on a `postgres:16` service, `go vet ./...`, `go build`, `bash scripts/check-test-ratio.sh --ci` | Zero failures, clean vet, ratio >= 1.3x |
| `frontend` | `tsc --noEmit`, vitest, `vite build` | Clean |
| `frontend-brand` | `npm ci`, `npm run build` | Succeeds |
| `e2e` | Playwright against a `postgres:16` service; results uploaded on failure | Zero failures |

The workflow token is read-only (`permissions: contents: read`) and checkouts use `persist-credentials: false`. The e2e job has not yet run on GitHub runners; its first runs may fail for environment reasons (the 60-second web server start in `frontend/playwright.config.ts`, a missing `createdb`). Whether `frontend-brand` and `e2e` become required checks is a branch-protection setting for Andy.

`scripts/check-test-ratio.sh` counts git-tracked Go files (a `find` fallback outside git, excluding `.claude` and `node_modules`). `scripts/test-postgres.sh` records each chunk's exit status in `<chunk>.rc`, fails when any chunk did not exit 0, and prints `bad chunks: N`.

The Go test template (`pg_testdb_test.go`) calls `seedDeals` after `initDB`, so tests still see the demo deals; the Playwright web server sets `SEED_DEMO_DEALS=1`.

---

## Database — PostgreSQL (Railway)

pennyai owns its own Railway-managed PostgreSQL instance (`DATABASE_URL`). The database is fresh as of 2026-10-03; the old `groflo` service and its database no longer exist. Backups, durability, and point-in-time recovery are handled by Railway; no application-level backup wrapper is required. The container starts the server binary directly.

---

## Required Environment Variables

Set these in Railway service settings:

```
# Core
PORT=8080
DATABASE_URL=
APP_BASE_URL=https://groflo.rallytasks.com
WEBHOOK_BASE_URL=https://groflo.rallytasks.com

# Rally sign-in (Clerk). Public values only: never set CLERK_SECRET_KEY or
# CLERK_WEBHOOK_SIGNING_SECRET (the server refuses to boot).
CLERK_ENABLED=1
CLERK_JWT_ISSUER=
CLERK_AUTHORIZED_PARTIES=
CLERK_FRONTEND_API_ORIGIN=

# Admin (Clerk user ids only)
ADMIN_CLERK_USER_IDS=

# Inbound email webhook: the ?secret= on the SendGrid Inbound Parse URL.
# Required. Unset means every inbound email is rejected with 403 (except
# under TEST_MODE), and the boot log warns.
EMAIL_WEBHOOK_SECRET=

# Stripe (brand deposits). Set both or neither. Without STRIPE_SECRET_KEY,
# POST /brand/deposit answers 503; without STRIPE_WEBHOOK_SECRET, the
# webhook answers 503 and paid deposits are not credited (the boot log warns
# when only the secret key is set). The webhook endpoint in Stripe must send
# payment_intent.succeeded, charge.refunded and charge.dispute.created: a
# refund or chargeback takes the deposit back out of the brand's funds and
# pauses its deals (SECURITY.md).
STRIPE_SECRET_KEY=
STRIPE_WEBHOOK_SECRET=

# Brand funds gate. Off (unset) by default: every swap accept still charges the
# $1.50 fee and holds the rebate in the brand ledger, and the brand's balance
# may go negative (shown as owed_cents on GET /brand/funding). Set to 1 only
# after brands can reach the portal at /brand and deposit: then an accept the
# brand's funds cannot cover is refused and the deal is not offered, and the
# deal's portal page says "New swaps are paused" (paused_for_funds on
# GET /brand/statement) until Add funds covers one fee plus one hold.
BRAND_FUNDS_REQUIRED=

# AI
ANTHROPIC_API_KEY=

# Optional
LOGODEV_TOKEN=
LOGODEV_SECRET=
GOOGLE_PLACES_API_KEY=
SENDGRID_API_KEY=
NPS_INTERVAL_DAYS=
SENTRY_DSN=
POSTHOG_API_KEY=

# Household nudges (web push). All three or none; none keeps nudges fully
# off. How to make the keys: "Household nudges" above. The private key is a
# secret.
VAPID_PUBLIC_KEY=
VAPID_PRIVATE_KEY=
VAPID_SUBJECT=

# Leave unset on Railway (see below)
REFERRAL_REDEEM_ENABLED=

# Shopper Cash out to Venmo. Off unless exactly 1. Set it only after the
# legacy rows are reconciled (see "Opening shopper Cash out" below).
SHOPPER_CASHOUT_ENABLED=
```

### Opening shopper Cash out

While `SHOPPER_CASHOUT_ENABLED` is unset, the Balance page shows the balance and "Cash out opens soon" instead of the button, and `POST /api/earnings/cashout` answers 403 (`cashout_closed`). Admin Start payout works either way.

Before setting `SHOPPER_CASHOUT_ENABLED=1`:

1. As an admin, open `GET /api/admin/payouts/legacy`. It lists two groups to reconcile:
   - `issued`: rows the old one-step Mark Paid marked issued. They have no payout, and nothing says whether the money was actually sent. For each row, check Venmo. If it was paid, set `status='paid', paid_at=issued_at`. If it was not paid, set `status='pending'` (a pending rebate with a verified receipt) or `status='verified'` (fully_free), with `issued_at=NULL` and `issued_by=''`.
   - `verified`: fully_free rebates verified before the brand ledger. They are grandfathered and keep the old payable rules. Check each row's receipt proof. A row without proof should be set to `status='ended'`.
   - `pending` and `pending_purchase`: rebates of brand-owned or retired demo deals accepted before the ledger. Once a receipt proves them, they become payable with no funding check. For each one, confirm that the brand funded it. If it did not, set `ledger_required=TRUE`, which makes the rebate wait for a `rebate_paid` ledger entry.
2. Confirm that no admin has an unrecorded manual Venmo transfer outstanding.
3. Set `SHOPPER_CASHOUT_ENABLED=1`. Rollback: unset it. Payouts already started stay in the admin's Sending list.

Payout safety, for reference: an admin claims a payout ("I'm sending this") before sending anything in Venmo. The recipient is frozen at claim. Mark sent (the Venmo transaction id) and Mark failed both need the caller's own active claim (30 minutes). Another admin's expired claim is taken over only after confirming, with a listed reason, that it was not sent.

**Never set on Railway:**

- `REFERRAL_REDEEM_ENABLED`: points redemption is paused (503, nothing written) unless this is exactly `1`. Unset is the production default. Setting it is not a safe rollback: it deducts points again with no payee, no fulfilment and no payout path.
- `SEED_DEMO_DEALS`: local development only. When it is `1` and `RAILWAY_ENVIRONMENT_NAME` is empty, `initDB` seeds the 8 demo swap deals into an empty `brand_deals` table. On Railway it is ignored.

### Demo swap deals

No brand agreed to the 8 demo deals (skippy→Jif, lacroix→Waterloo, tide→All Free Clear, ragu→Rao's, archer→Chomps, cheerios→Magic Spoon, folgers→Counter Culture, oreo→Partake). A boot without the opt-in sets `status = 'paused'` and `demo_retired_at = NOW()` once on brand-less active rows whose (competitor_product, offer_brand) pair is a demo pair. A stamped row is never touched again, so an admin can reactivate a real agreement and it stays active. Admin-created ownerless deals on other pairs are never touched. A local `go run .` without the opt-in also pauses previously seeded demo deals; set `SEED_DEMO_DEALS=1` to see demo swaps locally. Rollback: revert the commit, then `UPDATE brand_deals SET status='active' WHERE demo_retired_at IS NOT NULL`.

Frontend build values (`VITE_CLERK_PUBLISHABLE_KEY`, `VITE_CLERK_SIGN_IN_URL`, `VITE_CLERK_DOMAIN`, `VITE_ALLOWED_REDIRECT_ORIGINS`, `VITE_APP_URL`, `VITE_BRAND_PORTAL_URL`, `VITE_POSTHOG_KEY`) are Docker build args: Railway passes a service variable to the build only when the Dockerfile declares it as an `ARG`. `VITE_CLERK_DOMAIN` switches the frontend to satellite mode; leave it unset for first-party Clerk.

`VITE_CLERK_SIGN_IN_URL` must be Clerk's Account Portal for the Rally instance, `https://accounts.rallytasks.com/sign-in`. Do not point it at `www.rallytasks.com/sign-in`: that was the retired Timpager app and returns Railway's "Not Found". Changing any `VITE_*` value requires a rebuild, which Railway does when the variable is set.

`TEST_MODE=true` must never be set on Railway; the server refuses to boot with it there.

---

## Health Check & Monitoring

- **Endpoint:** `GET /health` → returns `{"status":"ok","frontend_ok":true,"db_ok":true}`
- **Railway:** healthcheck timeout 120s, restart on failure (max 5 retries)
- **Uptime monitor:** `.github/workflows/uptime.yml` checks `https://groflo.rallytasks.com/health` every 5 minutes through `scripts/uptime-check.sh`, which answers `up`, `blocked` or `down`. A 403 or 429 carrying a Cloudflare header, or a 403, 429 or 503 whose body is Cloudflare's challenge page, is `blocked`: health unknown, the job stays green with a warning, no redeploy, no issue. The retry runs only after a `down`. A `downtime` issue is opened only when the app goes from up to down (no open `downtime` issue yet) and says only what the redeploy did; while the outage lasts nothing more is written to it (no comments, so no issue can reach GitHub's 2,500-comment cap again). A recovery step closes open `downtime` issues with one "Recovered" note.
  - Repository variable `UPTIME_AUTO_REDEPLOY`: unset means no redeploy. Set to `true` to redeploy after two `down` checks; that needs the secrets `RAILWAY_TOKEN`, `RAILWAY_SERVICE_ID` and `RAILWAY_ENV_ID`. There is no cooldown, so every 5-minute run that sees two downs redeploys again.
  - Optional secret `UPTIME_BYPASS_TOKEN`: sent as the `X-Uptime-Token` header. Pair it with a Cloudflare WAF skip rule for `/health` that matches that header; without it the monitor reports `blocked` while Cloudflare challenges GitHub runners.

### Boot warnings

The server logs a warning, and still boots, when `EMAIL_WEBHOOK_SECRET` is empty outside `TEST_MODE`, when `STRIPE_SECRET_KEY` is set without `STRIPE_WEBHOOK_SECRET` ("deposits will be charged but never credited"), and when the `VAPID_*` settings are partly set or invalid ("Household nudges are off: ..."; nudges stay off).

### Operator actions after the 2026-12-02 remediation

1. Set `EMAIL_WEBHOOK_SECRET` on the `pennyai` service and put the same value on the SendGrid Inbound Parse URL as `?secret=...`, or inbound email stops. Make sure Inbound Parse posts the `SPF`, `dkim` and `envelope` fields (the default; not raw mode): mail without an aligned DKIM pass or SPF pass is silently ignored.
2. If `STRIPE_SECRET_KEY` is set, set `STRIPE_WEBHOOK_SECRET` too, before any brand deposit. Otherwise the webhook answers 503 and Stripe retries for up to 3 days.
3. Rotate `GEMINI_API_KEY` and `BLUECART_API_KEY` if either was ever set in production: past logs may hold them in request URLs.
4. Do not set `SEED_DEMO_DEALS` or `REFERRAL_REDEEM_ENABLED` on Railway.
5. After deploy, look for `[deals] retired N seeded demo deals (status paused)` in the logs (N up to 8 on the first boot, silence later) and check `SELECT status, demo_retired_at FROM brand_deals WHERE brand_user_id IS NULL`. Review the paused deals and anything accrued against them (open decision HYG-1).
6. Before the first payout run, review `swap_rebates` rows with `status = 'verified'` and `verified_at` over 30 days old: they now appear in the payout queue, and rows verified before the fix have no proof of purchase. Expect the queue to be short until shoppers verify purchases by receipt scan.
7. Someone with database access runs `SELECT COUNT(*), SUM(amount_cents) FROM redemptions` (and the count `WHERE status = 'pending'`) on production and reports the result to Andy. Each row is a user who was told $10 would be sent.
8. Optional: check for brand logos with `logo_mime = 'image/svg+xml'`; they now answer 404 and show the monogram.
9. Optional: review `[Brand Portal]` entries in `CONSIDER_FOR_ROADMAP.md` and `MUST_HAVES.md` added by self-registered brands before the fix.
10. To grant a brand premium until a grant path exists: `INSERT INTO brand_subscriptions (brand_user_id, tier) VALUES (<id>, 'premium') ON CONFLICT (brand_user_id) DO UPDATE SET tier = 'premium'`.
11. Uptime: leave `UPTIME_AUTO_REDEPLOY` unset unless Andy decides otherwise; add the Cloudflare skip rule and `UPTIME_BYPASS_TOKEN` if real health checks are wanted; stale `downtime` issues close on the first run that sees the app up, or close them by hand.


### Operator actions after the 2026-12-05 batch

1. **SendGrid headers.** After deploy, send one long test email (over 8,000 characters after cleaning, with no quoted history) from an address on a user account, and check that SendGrid accepts the reply with its custom headers (`Auto-Submitted`, `In-Reply-To`, `References`) and that one reply arrives. Look for `[email] reply sent for user <id>` or `[email] reply failed for user <id>` in the logs. A rejected send is already claimed and is never retried, so that user gets no reply for 24 hours.
2. **A/B events (HYG-17, Y8).** On boot, before the unique index `idx_ab_events_one_per_user` (`test_name, user_id, event`) is built, every repeat row in `ab_events` after the first gets its `event` renamed to `<event>:dup:<id>`. Nothing is deleted, and renamed rows no longer count as the key metric. A failed rename is logged as `[schema] WARNING HYG-17 ab_events dedupe failed`. Rollback: reverting the code leaves the index in place, so the old handler's repeat inserts fail on it.
3. **Stranded fully_free rebates.** Rebates accepted before Y14 may be `pending_purchase` though the shopper's receipt already verified the swap. Count them:

   ```sql
   SELECT sr.id, sr.user_id, sr.deal_id, sr.created_at
   FROM swap_rebates sr
   JOIN brand_deals bd ON bd.id = sr.deal_id
   WHERE sr.status = 'pending_purchase'
     AND bd.deal_type = 'fully_free'
     AND EXISTS (SELECT 1 FROM swap_claims sc
                 WHERE sc.swap_event_id = sr.swap_event_id
                   AND sc.user_id = sr.user_id
                   AND sc.status = 'verified');
   ```

   Report the count to Andy, who decides whether to backfill or retry them (BACKLOG.md).
4. **Background panics (HYG-11, Y7).** A panic in a background job now logs `[panic] background <name>` with a stack trace and goes to Sentry instead of stopping the server; watch for it. The fully_free reservation sweep and the long-email reply recover on their own and log without a stack trace or Sentry.

---

## Setting Up a New Railway Service

1. **Create service** in Railway, connect to GitHub repo
2. **Set branch** to `main`
3. **Add all environment variables** (see `.env.example`), including the `VITE_*` build values
4. **Deploy** — Railway builds the Dockerfile and starts the service
5. **Add custom domain** in Railway Settings > Networking and point DNS at Railway's target
6. **Verify:** `curl https://your-domain/health`

---

## Checklist Before Merging to `main`

- [ ] All Go tests pass (`go test -count=1 ./...` and `scripts/test-postgres.sh`, which fails on any chunk that did not exit 0)
- [ ] Test-to-code ratio >= 1.3x
- [ ] Frontend builds without errors
- [ ] E2E tests pass
- [ ] No secrets in committed code
- [ ] No breaking changes to API endpoints or DB schema
- [ ] PR reviewed and approved
