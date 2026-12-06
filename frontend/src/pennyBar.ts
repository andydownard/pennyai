// Penny's home bar shows one message at a time. A chime-in must not replace a message whose
// buttons still wait for an answer (the clear confirmation, a retry, the done message): the
// buttons would vanish with the question unanswered.

export type PennyButton = { label: string; onClick: () => void }

// True when the bar's buttons belong to a question. A toast's buttons (Review, Undo, a toast
// action) do not count: while the toast lasts it outranks a chime anyway, and after it ends a
// chime may replace its leftover buttons as before. toastBtns is the very array the toast put in
// the bar, so a question typed after the toast is told apart even when its labels match.
export function pennyAwaitsAnswer(btns: readonly PennyButton[], toastBtns: readonly PennyButton[] | null): boolean {
  return btns.length > 0 && btns !== toastBtns
}
