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

Lines the app ships (2026-12-04). Penny never repeats the server's own error text or a status code.

- Penny, any failed chat request: "I couldn't do that. Try again?" (with a Try again button)
- Penny, when the command parser fails and nothing was changed: "I couldn't do that just now. Your list is unchanged. Please try again in a minute."
- A message over 8,000 characters: "That message is too long. Send it in smaller parts." (the server's 400; today the chat shows the generic line above instead, see BACKLOG.md)
- The list failed to load: "I couldn't load your list." with a Try again button
- A trip that did not save: "I couldn't save your trip. Try again?"
- A join that did not go through: "Could not join right now. Try again."
- A share link that expired before sign-in finished: "This link has expired. Ask the sender to share again."
- A settings save that failed: "Something went wrong. Try again."

The L28 lines and the 8,000-character cap are the panel's (2026-12-02); Andy confirms them (INBOX.md).

## Empty States

Distinct message per context. Inviting, not empty. Encourage action.

- **Shopping list (empty):** "Your list is empty. Tell Penny what you need!"
- **Saved lists (none):** "No saved lists yet. Save your current list to reuse it."
- **Household (solo):** "Shopping solo? Invite your family to share this list."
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
