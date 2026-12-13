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
- A brand or admin budget cut below what the deal has committed: "Budget must be at least $X: $Y already spent plus $Z held for swaps awaiting a receipt." with the amounts filled in (Y14, PANEL-C). The admin page and the brand portal show the server's text as given.
- A fully_free accept with no budget left to reserve: "Deal budget exhausted" (Y3).
- Allergies and diets, more than 20 entries in a list or an entry over 40 characters: "Too many entries." (server 400; the app shows its generic failure line, open item). Over 30 saves an hour: "Too many requests. Give Penny a moment." (429).

### The long-email reply (Y5; owner decision and panel GO WITH CONDITIONS, 2026-12-05)

When an inbound email is still over 8,000 characters after cleaning, Penny processes the first part and sends one reply, from `noreply@groflo.io` (name "Groflo"), to the authenticated sender only. Subject and body are constants; nothing from the email is quoted.

Subject: "Penny read only part of your email"

```
Hi,

Your email was too long for me to read all of it. I read the first part and added what I found to your list.

To add the rest, send it to me in a shorter email.

Open your list: https://groflo.rallytasks.com

Penny
```

The HTML part is the same text, one paragraph per `<p>`, with the address as a link.

The L28 lines and the 8,000-character cap are the panel's (2026-12-02); Andy confirms them (INBOX.md).

## Shopping List Lines (2026-12-05)

- **Swipe delete (G28):** "Removed {item}." with an "Undo" button in Penny's bar for 5 seconds (owner decision 2026-12-05). `{item}` is the name as the row shows it, brand first unless the name already holds it. Panel GO WITH CONDITIONS, 2026-12-05.
- **Claimed badge (G31):** a housemate's first name (cut to 12 characters plus "…"), "You" for your own claim, or "Claimed" when no name is known. The badge is hidden from screen readers; the row's Edit label adds ", {First} is getting this", ", you're getting this" or ", someone is getting this". Panel GO WITH CONDITIONS, 2026-12-05.

## Swap Lines (2026-12-05)

- **fully_free accept (Y14, PANEL-C):** "Nice swap! Snap your receipt within 24 hours to get your rebate." It replaces "It's FREE! Add {brand} {product} to your cart — scan your receipt after purchase to get ${amount} back." The server sends it as `penny_line`. Penny still types it on a fully_free accept. Other deal types use the accept line below.
- **Swap accept (lane swap-ux, FIX_LIST 46):** "Swapped to {Brand}. Add your receipt by {date} to get up to ${Y} back." A free trial: "Added a free trial of {Brand}. ...". With no date: "Take a photo of your receipt to get up to ${Y} back." No celebration at accept.
- **Sponsored swap card (FIX_LIST 13):** chip and card label "Sponsored · {Brand}"; price line "Pay ${X} at the store. Up to ${Y} back after Penny checks your receipt. Add it by {date}."; a saving only as "{N}% less per unit." (FIX_LIST 47). Button "Swap", or "Add free trial" for a trial. Why this? sheet: "{Original} is on your list. {Brand} pays Groflo when you swap. Brands never see your name or your list." Buttons "Got it" and "Turn off sponsored deals". Penny after turning off: "Sponsored deals are off."
- **Receipt wording (owner decision 2026-12-13):** say "Take a photo of your receipt" and "Add your receipt by {date}". Reminder: "Up to ${X} coming. Take a photo of your receipt."
- **Earnings, a swap that ended (Y14, PANEL-C):** badge "Ended"; caption "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."

## Allergies and Diets (G30, PANEL-B item 2, 2026-12-05)

Shipped word for word.

- Penny, at the second item: "Does anyone in your household have a food allergy or special diet?" Buttons: "Yes" and "No".
- After "No": "Got it. You can add them later in Penny settings."
- After Save: "Got it. I'll remember that."
- After a failed save: "Something went wrong. Try again."
- Sheet title: "Allergies and diets". Line under it: "Penny keeps these out of your swaps and suggestions."
- Section "Allergies", chips: Peanuts, Tree nuts, Milk, Eggs, Gluten, Soy, Fish, Shellfish, Sesame. Stored as `peanut`, `tree nut`, `milk`, `egg`, `gluten`, `soy`, `fish`, `shellfish`, `sesame`.
- Section "Diets", chips: Vegetarian, Vegan, Halal, Kosher. Stored lowercase.
- Text field label "Anything else to avoid?", placeholder "Like mustard or corn". Each comma-separated entry is saved as an allergen.
- Buttons: "Save" and "Cancel".
- Settings row: "Allergies and diets", subtitle "Penny keeps these out of your swaps".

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

**Household nudges (web push) say exactly one of two things, and nothing else:**

- "Someone in your household is at the store"
- "Someone in your household added {count} items" ("1 item" for one)

A nudge names no one, since it shows on a lock screen, and never says "partner": Groflo does not know how members are related. No marketing pushes. The switch in Penny's settings is "Household nudges", with the caption "Get a note when someone in your household starts shopping or adds items. Nothing else." When the phone blocks notifications, the caption reads "Turn on notifications for Groflo in your phone settings."

In-app. Include who did what and when, so recipient knows immediately.

- "{partner_name} claimed {item}"
- "Penny thinks you're running low on {item}"
- "{partner_name} added {count} items"
- "Your saved list '{list_name}' is ready to load"
- "Trip total: ${amount} at {store_name}"

## Words to Avoid

| Jargon | Say instead |
|---|---|
| cart | list |
| coupon, promotion | deal, swap |
| grocery store | store |
| user, account, member | you, household |
| subscription, plan | plan |
| barcode scan | scan |
| item SKU | item |
| household administrator | you, creator |
| sync | update, share |
| notification, alert | nudge, reminder |
