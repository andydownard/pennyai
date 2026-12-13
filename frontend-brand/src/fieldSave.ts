// saveFieldError runs one deal-field save and returns the text to show beside
// the field: '' on success, else the server's refusal as given (for example
// the budget floor, PANEL-C B7). It never rejects. 'Failed to update deal' is
// the server's own generic line, used when there is no readable reason.
export async function saveFieldError(put: () => Promise<unknown>): Promise<string> {
  try {
    await put()
    return ''
  } catch (err) {
    const msg = err instanceof Error ? err.message : ''
    return msg && msg !== 'UNAUTHORIZED' ? msg : 'Failed to update deal'
  }
}
