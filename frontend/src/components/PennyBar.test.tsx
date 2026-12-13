// Penny's face always sits in her bar, beside her words, including on an empty list.

import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { createRef } from 'react'
import { PennyBar } from './PennyBar'

function renderBar(extra: Partial<React.ComponentProps<typeof PennyBar>> = {}) {
  return render(
    <PennyBar
      pennyText="What can I add?" pennyTyping={false} buttons={[]} toastError={false}
      keyboardOpen={false} disambig={[]} disambigIndex={0}
      onBrandPick={vi.fn()} onSkipDisambig={vi.fn()}
      pendingImages={[]} onRemoveImage={vi.fn()}
      chatText="" onChatTextChange={vi.fn()} chatLoading={false} onSend={vi.fn()}
      onPaste={vi.fn()} onAddPhoto={vi.fn()} onOpenCamera={vi.fn()}
      chatInputRef={createRef<HTMLTextAreaElement>()}
      {...extra}
    />,
  )
}

describe('PennyBar face', () => {
  it('shows her face by default', () => {
    renderBar()
    expect(screen.getByAltText('Penny')).toBeInTheDocument()
  })

  it('shows her words beside her face', () => {
    renderBar()
    expect(screen.getAllByText('What can I add?').length).toBeGreaterThan(0)
  })
})

describe('PennyBar action buttons (G28)', () => {
  it('each button is a native, focusable button with a hit area of at least 44 x 44 px', () => {
    const onClick = vi.fn()
    renderBar({ pennyText: 'Removed Milk.', buttons: [{ label: 'Undo', onClick }] })
    const btn = screen.getByRole('button', { name: 'Undo' })
    expect(btn.tagName).toBe('BUTTON')
    expect(btn.style.minHeight).toBe('44px')
    expect(btn.style.minWidth).toBe('44px')
    btn.focus()
    expect(document.activeElement).toBe(btn)
    btn.click()
    expect(onClick).toHaveBeenCalledTimes(1)
  })

  it('announces the message through the existing polite live region', () => {
    renderBar({ pennyText: 'Removed Milk.', buttons: [{ label: 'Undo', onClick: vi.fn() }] })
    const live = document.querySelector('[aria-live="polite"]')
    expect(live?.textContent).toBe('Removed Milk.')
  })
})
