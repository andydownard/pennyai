// Penny's home bar shows one message at a time. An ambient chime-in (a check-off or department
// chime) must not replace a question whose buttons still wait for an answer, such as the clear
// confirmation: the buttons would vanish unanswered. Other buttons (the done message, prompts,
// retries, toasts) are not questions, and chimes may replace them as before.

export type PennyButton = { label: string; onClick: () => void }

// Button arrays that belong to a question, marked where the question is asked.
const questions = new WeakSet<readonly PennyButton[]>()

// Mark these buttons as a question's answers, and hand them back for typePennyHome.
export function asQuestion<T extends readonly PennyButton[]>(btns: T): T {
  questions.add(btns)
  return btns
}

// True when the bar's buttons are a question's answers.
export function pennyAwaitsAnswer(btns: readonly PennyButton[]): boolean {
  return btns.length > 0 && questions.has(btns)
}
