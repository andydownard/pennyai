# Groflo — Content Guide

## Voice

Penny's voice — friendly, efficient, like a helpful friend who loves grocery shopping. Short sentences. Never preachy about savings. Never judgmental about food choices. Warm, practical, encouraging. Strunk & White. 8th-grade reading level. ESL-friendly: no idioms, no slang.

See [PENNY_PROMPT.md](./PENNY_PROMPT.md) for Penny's full personality: typewriter effect, chime-ins, idle reminders, personality quotes, and conversational warmth.

## Button Labels

| Say | Never say |
|---|---|
| Add Item | Create, New, Input |
| Claim | Take, Grab, I'll Get This |
| Share List | Invite, Send, Distribute |
| Save List | Create Template, Favorite, Pin |
| Check Off | Complete, Done, Mark |
| Swap | Replace, Switch, Substitute |
| Save | Update, Store, Apply |
| Cancel | Go Back, Dismiss, Close |

## Error Messages

Every error states what happened + what to do. No error codes, stack traces, JSON, or blame. Never make the user feel dumb.

- "Penny can't reach the internet right now. Your list is saved locally."
- "That item is already on the list."
- "Couldn't find that store. Try a different address or search online."
- "Something went wrong. Your list is safe."
- "Too many requests. Give Penny a moment."
- "That household invite code expired. Ask for a new one."

Lines the app ships (2026-12-05). Penny never repeats the server's own error text or a status code, except the too-long sentence below.

- Penny, any failed chat request: "I couldn't do that. Try again?" (with a Try again button)
- Penny, when the command parser fails and nothing was changed: "I couldn't do that just now. Your list is unchanged. Please try again in a minute."
- A message over 8,000 characters: "That message is too long. Send it in smaller parts." Penny types the server's 400 sentence, with no Try again button (W8, 2026-12-05). It is the only server text she repeats, matched word for word.
- The list failed to load: "I couldn't load your list." with a Try again button
- A trip that did not save: "I couldn't save your trip. Try again?"
- A join that did not go through: "Could not join right now. Try again."
- A share link that expired before sign-in finished: "This link has expired. Ask the sender to share again."
- A settings save that failed: "Something went wrong. Try again."
- A swap accept the server refuses as already accepted (409): "Something went wrong. Try again."
- A brand's fully_free budget below one rebate plus the fee: "Budget must be at least $X: one $Y rebate plus the $Z platform fee." with the amounts filled in (W5; panel GO, Small, 2026-12-05).

The L28 lines and the 8,000-character cap are the panel's (2026-12-02); Andy confirms them (INBOX.md).

## Shopping List Lines (2026-12-05)

- **Swipe delete (G28):** "Removed {item}." with an "Undo" button in Penny's bar for 10 seconds. `{item}` is the name as the row shows it, brand first unless the name already holds it. Panel GO WITH CONDITIONS, 2026-12-05.
- **Claimed badge (G31):** a housemate's first name (cut to 12 characters plus "…"), "You" for your own claim, or "Claimed" when no name is known. The badge is hidden from screen readers; the row's Edit label adds ", {First} is getting this", ", you're getting this" or ", someone is getting this". Panel GO WITH CONDITIONS, 2026-12-05.

## Household, Not Family (B-R1, 2026-12-05)

The panel's replacement lines, shipped word for word:

- Penny after the third item: "Want your household on this list too?"
- Penny's invite nudges: "Want your household on this list too? It takes a few seconds." and `Households that share a list never ask "Did you get milk?" again.`
- Onboarding, "Shop together" (house emoji): `Invite your household. Everyone sees the same list, so no one asks "Did you get milk?"`
- Share & Earn email: "...suggests brands, and keeps the whole household on the same list."
- Share screen button: "Invite someone to this list"

`copyVocabulary.test.ts` fails on "family" or "families" in any string literal or JSX text under `frontend/src`, test files excepted.

## Empty States

Distinct message per context. Inviting, not empty. Encourage action.

- **Shopping list (empty):** "Your list is empty. Tell Penny what you need!"
- **Saved lists (none):** "No saved lists yet. Save your current list to reuse it."
- **Household (solo):** "Shopping solo? Invite someone to share this list."
- **Shopping trips (none):** "No trips yet. Check off items to start tracking."
- **Completed items (none):** "Nothing checked off yet."

## Notifications

SMS and in-app. Include who did what and when, so recipient knows immediately.

- "{partner_name} claimed {item}"
- "Penny thinks you're running low on {item}"
- "{partner_name} added {count} items"
- "Your saved list '{list_name}' is ready to load"
- "Trip total: ${amount} at {store_name}"

## Words to Avoid

| Jargon | Say instead |
|---|---|
| cart | list |
| receipt | trip |
| coupon, promotion | deal, swap |
| grocery store | store |
| user, account, member | you, household |
| subscription, plan | plan |
| barcode scan | scan |
| item SKU | item |
| household administrator | you, creator |
| sync | update, share |
| notification, alert | nudge, reminder |
