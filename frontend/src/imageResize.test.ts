import { describe, it, expect, beforeEach } from 'vitest'
import { fitWithin, PHOTO_MAX_PX, RECEIPT_MAX_PX } from './imageResize'
import { rememberTrip, currentTrip, forgetTrip } from './tripStore'

describe('fitWithin (FIX_LIST row 37: receipts use the list photo resize)', () => {
  it('scales a tall phone photo to 1024 on the long side', () => {
    expect(fitWithin(3024, 4032)).toEqual({ w: 768, h: PHOTO_MAX_PX })
  })
  it('scales a wide photo to 1024 on the long side', () => {
    expect(fitWithin(4032, 3024)).toEqual({ w: PHOTO_MAX_PX, h: 768 })
  })
  it('keeps receipts at 1568 on the long side', () => {
    expect(fitWithin(3024, 4032, RECEIPT_MAX_PX)).toEqual({ w: 1176, h: RECEIPT_MAX_PX })
  })
  it('leaves a small photo alone', () => {
    expect(fitWithin(800, 600)).toEqual({ w: 800, h: 600 })
  })
})

describe('tripStore', () => {
  beforeEach(() => localStorage.clear())
  it('remembers the trip id the server returned', () => {
    rememberTrip({ success: true, trip_id: 42 })
    expect(currentTrip()).toBe(42)
  })
  it('forgets the trip once its receipt is read', () => {
    rememberTrip({ trip_id: 7 })
    forgetTrip()
    expect(currentTrip()).toBeUndefined()
  })
  it('ignores a body with no trip', () => {
    rememberTrip({ success: true })
    rememberTrip(null)
    rememberTrip({ trip_id: 'x' })
    expect(currentTrip()).toBeUndefined()
  })
})
