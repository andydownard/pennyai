# Groflo — Design Spec

## Onboarding Rules (Gate 1 Detail)

New user must add first item within 90 seconds with zero clarifying questions.

- **Assume reasonable defaults** — Penny infers quantity (milk → 1 gallon) and selects a popular brand. Do NOT ask clarifying questions.
- **Brand defaults from global popularity** — Use aggregate app-wide preferences (not personal/household tracking) for new users. Label clearly: "I picked [brand] based on popular choices."
- **Brand defaults respect dietary attributes** — If user has ≥3 items of same dietary attribute (organic, nut-free, vegan), prioritize matching attributes over popularity.
- **Brand correction is 1 tap** — ActionSheet with top 5 alternatives, each showing logo + name + dietary attributes. On selection: close sheet, update item, show confirmation toast ("✓ Changed to Organic Valley"), auto-dismiss 3s. No secondary confirmation modal.
- **Household invite after 3rd item** — Soft language: "Want to invite your family to this list?" Dismissal persists in localStorage — do NOT re-trigger in same or future sessions.
- **Popular brand fallback** — If Claude cannot infer brand, use global popularity or generic option ("Best Value", "Kroger brand"). No personal tracking of similar households.

## UI/UX Rules

### Settings (Penny's settings)

Settings is its own screen, reached from the Settings item in the menu (gear icon). `/settings` and the old `/penny` address open it. Profile holds only the name, photo, address and help link; Penny's settings are not there (owner decision 2026-11-08). Settings shows, top to bottom:

1. Penny avatar (40px) + name, with an email button
2. Divider (1px separator)
3. "Learn from my choices" toggle
4. "Reorder list by how I shop" toggle
5. Convenience/savings slider (only when autotune OFF, at bottom)

Autotune ON → slider hidden. Autotune OFF → slider appears with CSS transition (max-height 0.3s + opacity 0.25s). Do NOT use display:none toggling.

### Edit Item (short form)

Full-height sheet opened by tapping an item name. Top to bottom: brand (64px logo, name at 24px; tap to change it), Name, Size and Qty, then one quiet row each for Department, Priority (Normal or Urgent, applied at once, red when Urgent) and "I'll get it", then "More details" (Notes), History (only when there is history), Save, Delete item. Priority is a select, not a three-button bar: the backend has one urgent flag, so there is no Low. Design source: Edit item in the Claude Design prototype.

### Balance (Earnings screen)

Total earned: a 14px label above the total (24px, brand green). Beneath it two tiles: Coming (unverified money; quiet grey, clock icon) and Paid (brand green, check icon). One line says "Paid monthly by Venmo." and that coming money can change. A row's badge says Coming, Issued or Paid. Amber "Pending" is retired. Not built, pending backend: Cash out, an Available balance, expected-by dates, one Upload receipt for every swap. The 30% share is removed (owner decision 2026-11-05).

A row's date line is omitted when its timestamp cannot be read; a legacy timestamp without a zone is read as UTC. A row shows the original item's name only when that item belongs to someone in the household.

Open: "Paid monthly by Venmo." still ships (`EarningsScreen.tsx`), but no phone is on file, the Terms name no payout method, and points redemption is paused. The line needs Andy's payout decision and a panel (INBOX.md, 2026-12-03).

### Receipts screen

- "Snap your receipt" and "Snap new receipt" open the rear-camera picker from the Receipts screen itself. Penny's answer also shows there as a message, and the list of receipts is read again. While a photo is being read the screen shows nothing yet (open item).
- **Review card ("Help Penny learn").** Unsure lines start undecided: neutral colour, `aria-pressed` false. Save is disabled and dimmed until at least one line is answered. A partial answer saves, and only answered lines are sent. Copy: "Did I get it right?" (one line) or "Did I get them right?" (several); button "Save". A failed save shows "That did not save. Try again." and keeps her answers without reloading. The yes and no buttons are 44x44px, 16px apart. Panel: FE-24, GO WITH CONDITIONS (Customer Panel and Product Team, 2026-12-02).
- The card cannot appear against the current server: the server never leaves a named match at confidence `low`, and the screen shows the card only for `low` with a non-empty `matched_name`. Whether the card is dormant by design is an open question (BACKLOG.md).

### Saved lists (My Lists)

Each row's age comes from `updated_at`, else `created_at`, and is omitted when unreadable. Load and Delete send one request per tap; the confirm closes before the request is sent. The server still adds quantities on every load (LST-10 did not ship), so a second device or tab can still double-add.

### Shared list link

The public view (`/shared/<code>`) is read-only for signed-out visitors: the server sends the household invite code only to a signed-in viewer, plus `can_join: true` when the invite is live (LST-4, GO WITH CONDITIONS, 2026-12-02). The client half (FE-25: keep the share code across sign-in and fetch again) did not ship, so today a signed-out visitor sees no "Join This List" button and is not offered the join after signing in. See BACKLOG.md, P1.

After a join by link, Penny says "Welcome to the household! You're all sharing one list now." when the household has no name (it used to say "family").

### Admin dashboard

Lazy tabs are tried once (Metrics once per period). A failed tab shows "Could not load." and a Retry button. Changing the period resets the four period tabs; Feedback is not tied to the period. "Mark Paid" pays exactly the rebates on screen; if the list changed, it shows the existing failure toast.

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
