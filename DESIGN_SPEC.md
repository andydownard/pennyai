# Groflo — Design Spec

## Onboarding Rules (Gate 1 Detail)

New user must add first item within 90 seconds with zero clarifying questions.

- **Assume reasonable defaults** — Penny infers quantity (milk → 1 gallon) and selects a popular brand. Do NOT ask clarifying questions.
- **Brand defaults from global popularity** — Use aggregate app-wide preferences (not personal/household tracking) for new users. Label clearly: "I picked [brand] based on popular choices." As built (L27, 2026-12-04): a brand becomes the default only when at least two distinct users chose it and it holds at least 40% of all distinct-user picks for that category across every brand. One user picking a brand many times counts once. Ties go to the brand that sorts first.
- **Brand defaults respect dietary attributes** — If user has ≥3 items of same dietary attribute (organic, nut-free, vegan), prioritize matching attributes over popularity.
- **Brand correction is 1 tap** — ActionSheet with top 5 alternatives, each showing logo + name + dietary attributes. On selection: close sheet, update item, show confirmation toast ("✓ Changed to Organic Valley"), auto-dismiss 3s. No secondary confirmation modal.
- **Penny's onboarding questions** (G30, Y13, panel GO WITH CONDITIONS, 2026-12-05). Penny asks as items are added, never before the first item, so Gate 1 holds. In order: her name (first add; "By the way, what should I call you?" with "Add my name", which opens Profile and its name field, and "Skip". A name is saved only from that field, never from the chat box. While the question is up, a typed reply is neither saved nor parsed: it stays in the box and Penny says "Tap Add my name to set it in Profile, or Skip." Once the question is answered, typed text is parsed as items. FIX_LIST row 49, 2026-12-13), allergies and diets (the list reaches 2 items, flag `ob_diet`), the household invite (3 items), swaps (5 items), and the email nudge (session 2 on). Each is asked once per user; its flag is kept in localStorage and on the server. The allergy question is "Does anyone in your household have a food allergy or special diet?" with "Yes" (opens the Allergies and diets sheet) and "No" ("Got it. You can add them later in Penny settings."). The onboarding overlay is not rendered; the question is a Penny message, not an overlay step.
- **Household invite after 3rd item** — Soft language that names the household, never "family": Penny asks "Want your household on this list too?" (B-R1, W13, panel GO WITH CONDITIONS, 2026-12-05; every replaced line is in CONTENT_GUIDE.md). The onboarding overlay's "Shop together" step shows a house emoji (the overlay is not rendered today). `copyVocabulary.test.ts` (vitest) fails on "family" in user-facing strings under `frontend/src`. Dismissal persists in localStorage — do NOT re-trigger in same or future sessions.
- **Allergies and diets sheet** (G30, Y13). An action sheet titled "Allergies and diets": a line ("Penny keeps these out of your swaps and suggestions."), toggle chips under "Allergies" and "Diets" (`aria-pressed`, at least 44×44 px, a check mark when selected), a text field "Anything else to avoid?" whose comma-separated words are saved as allergens, then Save and Cancel. Save is disabled until something changes and sends one `PATCH /api/preferences` with both lists. After Save Penny says "Got it. I'll remember that."; a failed save says "Something went wrong. Try again." and keeps the sheet open with its choices. Strings and stored values are in CONTENT_GUIDE.md.
- **Popular brand fallback** — If Claude cannot infer brand, use global popularity or generic option ("Best Value", "Kroger brand"). No personal tracking of similar households.

## UI/UX Rules

### Settings (Penny's settings)

Settings is its own screen, reached from the Settings item in the menu (gear icon). `/settings` and the old `/penny` address open it. Profile holds only the name, photo, address and help link; Penny's settings are not there (owner decision 2026-11-08). Settings shows, top to bottom:

1. Penny avatar (40px) + name, with an email button
2. Divider (1px separator)
3. "Learn from my choices" toggle. Off means off on the server: nothing is learned or used, but allergies and diets still apply (2026-12-13). `POST /api/penny/forget` removes one learned fact for good; the "What Penny knows" Forget control is not built yet.
4. "Reorder list by how I shop" toggle
5. "Show sponsored deals" toggle, subtitle "Brands pay to suggest a swap. Each one is labeled." (`penny_deals`; on by default, owner decision 2026-12-13). Off means the server offers, restores and accepts no paid swap.
6. "Household nudges" toggle (bell icon), subtitle "Get a note when someone in your household starts shopping or adds items. Nothing else." Off by default, and per device: the server holds whether this device is on. Turning it on is the only time the browser asks for notification permission; a "no", or notifications already blocked, changes the subtitle to "Turn on notifications for Groflo in your phone settings." A failed save toasts "Something went wrong. Try again." Hidden where the browser has no web push (Safari on iPhone outside a Home Screen app) or while the server has nudges off. Build requirement 8; see DEPLOYMENT.md "Household nudges".
7. "Allergies and diets" row, subtitle "Penny keeps these out of your swaps" (G30, Y13). It opens the Allergies and diets sheet, filled from `GET /api/preferences`; a save toasts "Got it. I'll remember that."
8. Convenience/savings slider (only when autotune OFF, at bottom). It matches its labels: the Savings end shows every deal, the convenience end (0 to 33) only deals worth more than $1.

Autotune ON → slider hidden. Autotune OFF → slider appears with CSS transition (max-height 0.3s + opacity 0.25s). Do NOT use display:none toggling.

**Your data** (build requirement 6) closes the screen: "Download my data", then "Delete my account" (red outline). Download asks the server for a file; the row reads "Preparing your file." (with "We'll email it to you." only when the server will email the link) and then becomes "Download ready", a link to the file that works for 24 hours. Delete asks first in an alert, "Delete your account?", with Cancel and a red Delete. The server writes its text: "You have $X to cash out. Do that first. Money still coming can't be paid after you delete." when money is available, then "Your list and history are deleted within 30 days." While the server deletes, the button reads "Deleting your account…"; then the person is signed out. Help answers "How do I get a copy of my data?" and "How do I delete my account?" with the same two rows.

### Edit Item (short form)

Full-height sheet opened by tapping an item name. Top to bottom: brand (64px logo, name at 24px; tap to change it), Name, Size and Qty, then one quiet row each for Department, Priority (Normal or Urgent, applied at once, red when Urgent) and "I'll get it", then "More details" (Notes), History (only when there is history), Save, Delete item. Priority is a select, not a three-button bar: the backend has one urgent flag, so there is no Low. Design source: Edit item in the Claude Design prototype.

The sheet shows the list's copy of the item (FE-19, W9, 2026-12-05), so when a claim or urgent change fails and the list rolls back, the sheet rolls back too. When the item leaves the list (a housemate deleted it, a clear took it), the sheet closes (Y1, 2026-12-05). Deleting from the sheet has no undo (open item).

### Balance (Earnings screen)

Total earned: a 14px label above the total (24px, brand green). Beneath it two tiles: Coming (unverified money; quiet grey, clock icon) and Paid (brand green, check icon). One line says "Paid monthly by Venmo." and that coming money can change. A row's badge says Coming, Issued or Paid. Amber "Pending" is retired. Not built, pending backend: Cash out, an Available balance, expected-by dates, one Upload receipt for every swap. The 30% share is removed (owner decision 2026-11-05).

A rebate that ended (Y14, 2026-12-05) stays listed with a neutral "Ended" badge and the caption "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap." Its amount is shown in grey, it has no upload control, and it counts toward no total.

A rebate whose receipt is in with a line waiting for the shopper's OK (`needs_ok`, PR 160) reads "Receipt in · Needs your OK". Its sheet says "Your receipt is in. Penny needs your OK on one item." with a "Check your receipt" button that opens that receipt; it never shows the ended caption. While any rebate waits for an OK, the Coming card says "One item needs your OK." ("N items need your OK.") with the same button, ahead of "Add receipt".

A row's date line is omitted when its timestamp cannot be read; a legacy timestamp without a zone is read as UTC. A row shows the original item's name only when that item belongs to someone in the household.

A receipt upload from a row that fails says why in that row's sheet, in the server's words (or "Something went wrong. Try again."), and only there; the row keeps its upload button, and the next try clears the message.

Open: "Paid monthly by Venmo." still ships (`EarningsScreen.tsx`), but no phone is on file, the Terms name no payout method, and points redemption is paused. The line needs Andy's payout decision and a panel (INBOX.md, 2026-12-03).

### Receipts screen

- "Snap your receipt" and "Snap new receipt" open the rear-camera picker from the Receipts screen itself. Penny's answer also shows there as a message, and the list of receipts is read again. While a photo is being read the screen shows nothing yet (open item).
- **Review card ("Is this what you bought?").** Unsure lines start undecided: neutral colour, `aria-pressed` false. Save is disabled and dimmed until at least one line is answered. A partial answer saves, and only answered lines are sent. Copy: "I couldn't read one line clearly. Tap Yes if it's the item shown, or No if it isn't." (one line) or "I couldn't read N lines clearly. For each, tap Yes if it's the item shown, or No if it isn't." (several); button "Save". A failed save shows "That did not save. Try again." and keeps her answers without reloading. The yes and no buttons are 44x44px, 16px apart. Panel: FE-24, GO WITH CONDITIONS (Customer Panel and Product Team, 2026-12-02).
- The card shows when the receipt matcher sends a line to review (PR 160): it sets the line to `low` with the swap's brand, product and size as `matched_name`. Only the shopper who sent the receipt sees it and can answer.

### Saved lists (My Lists)

Each row's age comes from `updated_at`, else `created_at`, and is omitted when unreadable. Load and Delete send one request per tap; the confirm closes before the request is sent.

Loading a saved or shared list never raises the quantity of an item already unchecked on the list (LST-10, L27, panel GO WITH CONDITIONS, 2026-12-02). It only fills a blank brand, size, notes or emoji; a checked item is re-added as before. Loading twice, from a double tap, a retry or a second person in the household, leaves the list as one load did. With `mode=overwrite` the server reads the saved items first and clears the list only after that read succeeds; a failed read answers 500 "Failed to load saved list" and the list is untouched. Whether a load should instead add up quantities is Andy's call (INBOX.md).

### Shared list link

The public view (`/shared/<code>`) is read-only for everyone (FIX_LIST row 6, 2026-12-13). It shows a frozen copy of the list made when it was shared (`shared_links.snapshot_json`), never the live list, and it never carries a household invite, so "Join This List" no longer appears. Joining a household is only through Share List's invite (`/join/<code>`). Links made before the copy existed show "This link has expired".

After a join, Penny says "Welcome aboard, <name>! You're all sharing one list now." When the joiner has no name, she says "Welcome to the household! You're all sharing one list now." (`handlers_social.go`).

### Invite sheet

When the invite sheet opens it mints the household `/join/<code>` link (FE-6, W9, 2026-12-05), one request at a time; until it arrives the sheet says "Creating link…". The QR code and the share button use the same link, so scanning lands on the join prompt, never on a Share & Earn link. An unshared link is reused for up to 24 hours; once shared or copied it is dropped, and the next open mints a new one. A link belongs to the person who minted it: if someone else signs in on the same page, it is not shown again.

### Join prompt

A `/join/<code>` link and a shared-list invite both open the same prompt; nothing joins until the person taps (FE-4, FE-25, L19, panel GO WITH CONDITIONS, 2026-12-02). `/join` lands on home with the prompt. Its title is "<name> wants to shop together!", or "Shop together!" when the invite names no one (a `/join` link never does).

- The Join button stays disabled until the app knows whether the person shares a household with anyone. If they do, the prompt adds "You'll leave your current household. Your own items come with you." and the second button reads "Keep my current list" instead of "Start my own list".
- A failed join from a dropped connection, a timeout (15 s), 429 or 5xx shows "Could not join right now. Try again." and keeps the code for another try. Any other refusal shows the server's reason, or "Could not join — the invite may have expired", and drops the code.
- After a join or a leave, the list, the people in the household and the live stream switch to the new household.
- Sign-out forgets every waiting invite (SECURITY.md).
- Analytics events (no codes, no names): `join_prompt_shown`, `join_confirmed`, `join_declined`, `join_failed` (each with `source` and `in_household`; `join_failed` adds `status`) and `share_join_tapped` (`signed_in`).

### Shopping list

- **Check-off and urgent send the wanted state** (FE-8, L29): `{"checked": bool}` or `{"urgent": bool}`, never a bare flip, so a repeat or a housemate's tap cannot undo it. Every check-off goes through one durable queue (Build req 7, PR 164; `frontend/src/offlineQueue.ts`):
  - Each op is "set checked to X" with an op id, the item version the shopper saw, and the account and household it was made in. It is saved in IndexedDB before it is sent; a newer tap swaps an unsent op in one transaction. A failed save says "Couldn't save this change on your phone." and the change is still sent.
  - It queues on any failed request (network, 5xx, 429), not only when the browser says offline, and retries on reconnect, on return to the tab and every 15 seconds. A sent op is never replaced; the next tap for that item waits behind it and starts from the version it committed (`op_version`).
  - A version conflict keeps the other phone's change and drops the later taps for that item; Penny says "{Item} changed on another phone. Tap again if you still need it." A 404 or a scope refusal drops the op quietly and reloads the list.
  - A reload keeps the queue. Taps made before `/auth/me` answers wait and go out under the first confirmed account and household. A confirmed change of account or household drops the queue, never sends it; a failed lookup leaves it alone. Sign-out clears it.
  - The line reads "Offline. N changes waiting to sync." while waiting, and "All changes synced." only after the server has acknowledged every change. No em dash.
- **A failed load says so** (FE-3, L29). With nothing on screen, the list shows "I couldn't load your list." and a Try again button, not the empty state. A failed refresh keeps the last good list. A load that ended because the session expired is not reported as a failure.
- **Done message** (FE-10, L30). When every item is checked, the button reads "Clear checked items" and clears checked items only.
- **Penny's clear buttons clear what she counted** (B-R2, W7, 2026-12-05). "Clear N checked items", "Clear entire list (N items)" and "Yes, clear all N items" send the ids of the items on screen when Penny asked, so an item a housemate added meanwhile stays. Since Y1 (2026-12-05) the done message's "Clear checked items" sends the ids of the items checked when Penny showed it, and save-then-clear and the trip summary (`DoneSummaryModal`) send the ids of the items checked when the shopper tapped, so an item checked later is not deleted unseen.
- **Clear and undo on the server** (LST-8, B-R2, W7). `POST /api/list/clear` takes an optional body `{"ids": [int]}` (at most 2,000; a malformed body is 400). With ids, only those household items are deleted, checked ones only unless `?all=true`; with no body it clears as before. 60 clears per user per hour (429). The delete and the stash share one transaction, so `users.last_cleared_items` holds exactly the rows the last non-empty clear deleted; a clear that deletes nothing keeps the old stash. Penny's undo takes the stash under a row lock (`FOR UPDATE`) and empties it, so two undos restore once; items that fail to re-insert go back into the stash.
- **Swipe delete waits, with Undo** (G28, W12, panel GO WITH CONDITIONS, 2026-12-05). A swipe left past 80 px hides the row, and Penny says "Removed {item}." with an Undo button. The DELETE is sent only when the 5-second window ends (`UNDO_WINDOW_MS`; owner decision 2026-12-05, Y1), or at once on a second swipe, any other Penny message, leaving home, the page going hidden, `pagehide` or unmount; the page-leaving cases send a keepalive DELETE with the session cookie. Undo shows the row again and reloads the list; nothing is re-inserted, and `/api/list/restore` is never called. A 404 is silent; any other failure puts the row back, shows the existing error toast and reloads. A list reload during the window keeps the row hidden. Penny's action buttons (Undo, Review and the like) have a 44×44 px hit area. Analytics: `item_swipe_undo` and `item_swipe_delete_committed`, with no properties.
- **Who checked it off** (Y2, owner decision 2026-12-05). The server records the checker in `list_items.checked_by` and `checked_at` (both nullable, no backfill). Toggle, a chat check, a receipt check-off and a restore set them; an uncheck and a re-add clear them; a repeat check keeps the first checker. List JSON adds `checked_by_id` and `checked_by_name`, both null unless the checker is the item's owner or in the owner's household. Nothing shows them yet; a panel will design it.
- **Ambient chimes wait for answers** (Y1, Y15, 2026-12-05). A check-off chime or a department-done chime is skipped while Penny's bar holds a question (buttons marked with `asQuestion`, `pennyBar.ts`), so the answers never vanish unanswered. The marked questions are: the clear confirmations, the saved-list picker, the name question, the allergy, household and email questions, and the after-shopping receipt question. The store reorder chime and the trip chime are not ambient and always show.
- **Claimed badge** (G31, W14, panel GO WITH CONDITIONS, 2026-12-05). A claimed, unchecked item shows a badge: the claimer's first name (12 characters, then "…"), "You" for your own claim (matched by user id, never by name), or "Claimed" when there is no name. The badge is `aria-hidden`; the row's Edit label says it instead (CONTENT_GUIDE.md). A checked item shows no badge.
- **Tap targets, text sizes, check-off** (FIX_LIST rows 44, 45, 52; 2026-12-13). Every tap target is at least 44 x 44 px; a small pill or dot sits inside a 44 px button, and no negative offset goes past its container's padding, so no hit area is clipped. Switches carry a spoken label (the claim switch says "I'll get it"). No text is under 13 px (`FONT_2XS`); form fields are `max(16px, 1rem)` so iOS does not zoom. `fontFloor.test.ts` and `tapTargets.test.tsx` enforce this. iPhone ignores vibration, so a check-off also shows: the circle pops and the row flashes green for 700 ms.
- **Analytics** (FIX_LIST row 51; 2026-12-13). No Google Analytics, in the app or on the marketing site. PostHog gets event names plus an allow-list of fields (`analytics.ts`: counts, share method, source, status, month and similar), never money amounts, brands or deal IDs. Sentry gets error reports. The privacy policy lists both, and the photo, receipt-check and inbound-email processors.
- **Link previews** (FIX_LIST rows 40, 41; 2026-12-13). Previews point at `groflo.rallytasks.com`. `/r/` (referral), `/join/` (household invite) and `/shared/` (shared list) each have their own title and description; only `/join/` promises a household.

### Store Mode (`/store`)

Replaces Trip Planner (owner decision). Design: `StoreMode.dc.html`. `frontend/src/components/StoreMode.tsx`.
- Entry: "I'm at the store" on Home, full width just above Penny's bar (thumb zone), shown while something is unchecked. The button and the Store Mode title use the `store` icon from `PageIcon.tsx`.
- The list sorted by the department order learned for the store (`GET /api/list/department-order?store=`), else the usual layout; other departments follow A to Z. Each department header shows how many are left.
- Rows are at least 56 px. A tap anywhere checks an item off or back on; the check circle is on the right edge. A checked row stays in place, dimmed and struck through. A row with an accepted paid swap says "Sponsored · {Brand}".
- The quiet sync line (see Shopping list). Live updates, the reconnect refresh and the return-to-tab refresh run here as on Home.
- Screen Wake Lock while the page is open, asked for again when the tab comes back; nothing happens where the browser has none.
- On open it records the chosen store (`PUT /api/household/store`) so the trip can be saved with it.
- One "Done shopping" button (filled once everything is checked) goes to the receipt flow. Empty list: "Your list is empty" with "Go to my list". All checked: "Everything is checked off", and Penny's line says "That's everything."

### Trip summary

The summary's title is "Nice work!" with a check mark; no trip is announced as the first (FE-12, L30, panel GO WITH CONDITIONS; a real first-trip flag is Andy's call, INBOX.md). Finishing runs once per tap. It saves the checked items to "My Groceries" first; if that save fails, the toast says "I couldn't save your trip. Try again?", and the trip and the list stay as they were (FE-18). Closing the summary while the save runs leaves the trip and the list as they are.

### Toasts and Penny's errors

- Toasts show on every signed-in screen (FE-11, L30). Home, My Lists, Share, Admin and Receipts draw their own; the rest get it from the shared wrapper (`TOAST_OWN_SCREENS`, `App.tsx`).
- Penny never repeats a raw server error or a status code (FE-16, L31, panel GO WITH CONDITIONS). A failed chat request says "I couldn't do that. Try again?" with a Try again button; the server's text goes to the console only. A few toasts still show the server's text (BACKLOG.md).
- **Try again sends once** (W8, 2026-12-05). The 429, error and network replies share one retry: it puts the text and photos back and sends once. A second tap, or a tap while a send is still running, does nothing. The 8-second "taking longer" nudge's Try again does nothing while its command runs, and nothing after the answer arrives.
- **Too long** (W8). A 400 whose error is exactly "That message is too long. Send it in smaller parts." is typed by Penny, with no button. The text is not put back in the box (open item).
- **Swap accept** (G29, W10, 2026-12-05; revised by lane swap-ux, FIX_LIST 13/46/47). One accept request per list item is in flight at a time; a second tap does nothing. A 409 toasts "Something went wrong. Try again." Penny then types "Swapped to {Brand}. Add your receipt by {date} to get up to $Y back." (a free trial: "Added a free trial of {Brand}. ..."). The date is the server's `receipt_by` from the accept answer, set at accept time (the fully_free reservation window, else the deal's `receipt_grace_days`, never after the deal ends), in the shopper's local time, with the clock time when it is under two days away. Without a date: "Take a photo of your receipt to get up to $Y back." The server's `penny_line` is used for a fully_free accept, and when the offer is not on screen. Nothing is celebrated at accept: no confetti, no first-swap line, no share card, and the header does not move. The app then reloads `/api/earnings` so the receipt reminder and claim flags appear on the first swap.
- **Sponsored swaps** (FIX_LIST 13). Before any tap the row shows a "Sponsored · {Brand}" chip; tapping it opens the card. The card leads with "Sponsored · {Brand}" and "Why this?", then "Pay $X at the store. Up to $Y back after Penny checks your receipt. Add it by {date}." It says "N% less per unit." only when the server's `savings_percent` is above 0, which it is only when the unit price is lower after normalizing units (oz, lb, g, kg; fl oz, ml, l; ct). Unknown or mixed units make no claim, and after a store price replaces a shelf price only sizes can support a claim (FIX_LIST 47). A free trial says "Add free trial" and "Keep your original item.", never "instead of". "Why this?" says "{Original} is on your list. {Brand} pays Groflo when you swap. Brands never see your name or your list.", lists the brand's own points under "From {Brand}", and offers "Turn off sponsored deals" (`penny_deals=false`; offer requests already in flight are dropped, `swapGate.ts`).
- **Home header** (FIX_LIST 46). It shows only `available_cents` from `/api/earnings` (proven rebates past their hold, not yet paid; `payableRebateSQL`). It loads on every signed-in screen change. A failed load shows "Balance", never $0.00 (aria "View balance, ..."). The receipt reminder ("Up to $X coming. Take a photo of your receipt.") uses only `needs_receipt_cents` (accepted rebates with no receipt claim in). A receipt the shopper sent that has a line waiting for their answer shows "One item needs your OK. Tap to check your receipt." ("N items need your OK.") instead (`needs_ok_count`, PR 160), and the tap opens that receipt (`needs_ok_receipt_id`, the oldest) once. The count is the receipt sender's: a line flagged for a housemate's swap asks the housemate who sent the receipt, since only they can answer it. A receipt is read after its scan answers, so after a scan the app reads the summary again every 4 seconds while `receipts_reading` is true (at most 30 times), and the prompt appears when the read is done.
- **One interruption at a time on Home** (owner decision, prototype v2). Removed: the NPS modal on app open, the done overlay ("You're done!", "Saved this trip"), confetti, the first-swap celebration, the 8-second post-swap share card, the Trip Planner (entry point and sheet; Store Mode replaces it), the Wrapped card at the top of Savings, and the milestone modal. Wrapped stays reachable from a quiet "See your monthly recap" link on Savings. Finishing the list is Penny's line; with swaps on the trip she says "All checked off. Take a photo of your receipt to get up to $X back." The NPS question shows at most once per session, right after a receipt is read, under the server throttle (`NPS_INTERVAL_DAYS`) and the saved 90-day dismissal (`useNpsPrompt`). Milestones speak through Penny's line on Home, once each: "You've passed {$N} in rebates with Groflo. Nice work." (`useMilestoneLine`, acknowledged via `/api/milestones/ack`). With a fully_free offer on screen, Penny types the server's `penny_line` on accept.
- When a settings save fails, the "Show sponsored deals", "Learn from my choices" and "Reorder list by how I shop" toggles roll back, and every failed save, the Penny slider's included, toasts "Something went wrong. Try again." (FE-13, L31). The slider is not moved back. A 401 is left to the session-expired handler.

### Admin dashboard

Lazy tabs are tried once (Metrics once per period). A failed tab shows "Could not load." and a Retry button. Changing the period resets the four period tabs; Feedback is not tied to the period. "Mark Paid" pays exactly the rebates on screen; if the list changed, it shows the existing failure toast.

As built (L32, 2026-12-04):

- The dashboard and analytics query through the PGDB wrapper (`adminDB()`), so they show real figures on PostgreSQL instead of silent zeros.
- Weekly cohorts are labelled with the ISO year and ISO week in UTC (`2026-W01`), so the last days of December and the first days of January land in the right cohort. The Cohorts tab shows the label as it comes ("2026-W49"; W6, 2026-12-05).
- DAU, WAU and MAU count users with an activity day: a UTC day on which they signed in or used a session (`user_activity_days`; HYG-16, W6, 2026-12-05). A live session alone no longer counts. Expect a sharp drop against earlier rows, whose DAU counted every user with a live session.
- Category alerts are inserted at most once per alert type, brand and category in any 7 days, so a lasting condition surfaces once a week, not on every run and deploy.
- **A/B resolve** (`POST /api/admin/ab-tests/{name}/resolve`): 404 for an unknown test, 400 when the winner is not one of its variants, 409 `{"error":"already resolved","winner":...}` when it was resolved with another winner, and 200 again for the same winner. 60 calls per admin per 10 minutes (429). Once resolved, every user gets the winner as their variant, and the test records no more events.
- **A/B events** (`POST /api/ab/event`; HYG-17, Y8, 2026-12-05). Only an active test's key metric is stored, at most one row per user per test and event (unique index `idx_ab_events_one_per_user`); a repeat keeps the first row. The value is clamped to [0, 1000]. Names over 64 bytes answer 400; over 60 calls a minute per user, 429. Any other event that is not stored still answers 200. Rows from before the index are kept, repeats renamed (DEPLOYMENT.md). A missing value counts as 1; a value sent is stored as sent, so 0 stays 0 (FIX_LIST row 54).
- **A/B assignment** (`GET /api/ab/variant`, and Penny's server-side `onboarding_v2` check; FIX_LIST row 54, 2026-12-13). A test assigns the household, so everyone on one list sees the same variant; a person with no household is their own unit. Someone who joins another household takes that household's variant. The split is an FNV-1a hash of the test name and the household, so each test splits households on its own. An event is filed under the variant the person's household had when it was sent. The app keeps no copy of a variant (`frontend/src/ab.ts` only reports events), so a join or leave never leaves a stale one. At deploy, a one-time data migration (`ab_tests_household_split_2026_12_13`, decided for Andy 2026-12-13) handles the two tests live at the change. `onboarding_v2` restarts: its measurement window starts again, and its events from the old per-person split are kept but renamed `<event>:old_split`, so they no longer count. `swap_cta_copy` is paused, because the swap card has shown everyone the same words since PR 159. A paused test serves no variant and records no events, and its old events stay as they were.

### Auth Screens

- There is one sign-in screen (`LoginScreen.tsx`): PennyAvatar, Penny's text, "Continue with Rally", legal links. It collects no credentials; Rally (Clerk) hosts them. Phone-code, Google, email/password and magic-link screens were removed 2026-10-03. SMS consent is not asked on this screen.
- Copy never says SSO, bot, AI, or assistant.
- Footer: the Groflo, Privacy and Terms links are not dimmed; Privacy and Terms are underlined. `#525252` on `#F7F6F3` is 7.2:1. The consent paragraph above them is still at opacity 0.7 (open item).

### Touch Targets & Contact Actions

- Minimum 44x44px touch targets, 16px gap minimum between icons
- Use `sms:` link for Penny's phone (not `tel:`)
- Icon-only on mobile for text/email/add-to-contacts — no displayed numbers or addresses

### Navigation Menu Order

Profile (the name row, first) → 1. Shopping List → 2. My Lists → 3. Settings → 4. Dashboard (admin only) → Sign out (last). Share & Earn is reached by address only.
