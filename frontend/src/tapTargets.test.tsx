// FIX_LIST row 44: every tap target is at least 44 x 44 px and has a spoken name.
// jsdom does no layout, so the test reads the inline size each button sets.

import { describe, it, expect, vi } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { createRef } from 'react'
import { PennyBar } from './components/PennyBar'
import { ReviewSheet } from './components/ReviewSheet'
import { ToggleSwitch } from './components/ToggleSwitch'
import { ItemRow, type ListItem } from './components/ItemRow'

vi.mock('./components/PennyAvatar', () => ({ PennyAvatar: () => <img alt="Penny" /> }))
vi.mock('./components/BrandLogo', () => ({ BrandLogo: () => <span /> }))

const px = (v: string) => (v.endsWith('px') ? parseFloat(v) : 0)

/** Every button in the container: a spoken name, and 44 x 44 px or more. */
function expectTargets(container: HTMLElement) {
  const buttons = Array.from(container.querySelectorAll<HTMLElement>('button, [role="switch"]'))
  expect(buttons.length).toBeGreaterThan(0)
  for (const b of buttons) {
    const name = b.getAttribute('aria-label') || b.textContent?.trim()
    expect(name, b.outerHTML.slice(0, 120)).toBeTruthy()
    const w = Math.max(px(b.style.width), px(b.style.minWidth))
    const h = Math.max(px(b.style.height), px(b.style.minHeight))
    expect(w, `${name} width`).toBeGreaterThanOrEqual(44)
    expect(h, `${name} height`).toBeGreaterThanOrEqual(44)
    // A negative offset larger than the container's 8px padding would clip the hit area
    // inside a scrolling or overflow-hidden row.
    for (const v of [b.style.marginTop, b.style.marginBottom, b.style.top, b.style.right]) {
      expect(px(v || '0px') >= -8 || !v.endsWith('px'), `${name} offset ${v}`).toBe(true)
    }
  }
}

function bar(extra: Partial<React.ComponentProps<typeof PennyBar>> = {}) {
  return render(
    <PennyBar
      pennyText="Hi" pennyTyping={false} buttons={[{ label: 'Undo', onClick: vi.fn() }]} toastError={false}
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

const milk = { product_category: 'Milk', current_brand: 'Horizon', alternatives: ['Horizon', 'Organic Valley'] }

describe('tap targets', () => {
  it('Penny bar: camera, library, send and action buttons', () => {
    expectTargets(bar().container)
  })

  it('Penny bar: brand choices, Skip, and photo remove buttons', () => {
    expectTargets(bar({ disambig: [milk], pendingImages: ['data:a'] }).container)
    expectTargets(bar({ disambig: [milk], keyboardOpen: true }).container)
  })

  it('Penny bar: OK and Change on an auto-picked brand', () => {
    expectTargets(bar({ disambig: [{ ...milk, auto_assigned: true }] }).container)
  })

  it('review sheet: quantity, remove, add more, Undo all and Done', () => {
    const item = { id: 1, name: 'Milk', brand: '', quantity: 2, size: '', department: 'Dairy', emoji: '' } as unknown as ListItem
    render(
      <ReviewSheet
        lastAdded={[item]}
        lastSkipped={[{ parsed: { name: 'Eggs', brand: '', quantity: 1, size: '', department: 'Dairy', emoji: '' }, existing_id: 2 }]}
        items={[item]} onClose={vi.fn()} onUpdateQuantity={vi.fn()} onDeleteItem={vi.fn()}
        onUndoAll={vi.fn()} onAddSkipped={vi.fn()} onOpenDetail={vi.fn()}
        listStyles={{ sheetTitle: {}, sheetButton: { minHeight: '48px', minWidth: '44px' }, sheetDeleteBtn: { minHeight: '48px', minWidth: '44px' } }}
      />,
    )
    const sheet = screen.getByRole('button', { name: 'Done' }).parentElement as HTMLElement
    expectTargets(sheet)
  })

  it('toggle switch: 44 x 44, a spoken name, and a click that does not reach the row around it', () => {
    const onChange = vi.fn()
    const onRow = vi.fn()
    const { container } = render(<div onClick={onRow}><ToggleSwitch value={false} onChange={onChange} label="I'll get it" /></div>)
    expectTargets(container)
    const sw = screen.getByRole('switch', { name: "I'll get it" })
    expect(sw).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(sw)
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onRow).not.toHaveBeenCalled()
  })

  it('item row: the check-off button', () => {
    const item = { id: 1, name: 'Milk', quantity: 1, checked: false, urgent: false, created_at: '', claimed_by_id: null, claimed_by_name: '', swap_savings_cents: 0, emoji: '' } as unknown as ListItem
    render(
      <ItemRow item={item} isNew={false} currentUserId="u1" onToggle={vi.fn()} onTap={vi.fn()} onDelete={vi.fn()}
        onLongPress={vi.fn()} onSwapAccept={vi.fn()} onSwapDecline={vi.fn()} />,
    )
    const btn = screen.getByRole('button', { name: 'Check off Milk' })
    expectTargets(btn.parentElement!)
  })
})
