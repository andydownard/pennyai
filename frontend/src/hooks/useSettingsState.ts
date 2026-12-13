// =============================================================================
// useSettingsState — Custom hook for settings-related state, handlers, and effects
//
// Extracted from App.tsx to reduce file size. Contains:
//   - Settings form state (name, email, address, etc.)
//   - Penny configuration state (slider, autotune, store order)
//   - Household member & invite state
//   - Referral state
//   - Settings load/save handlers
//   - Invite handler (share link)
//   - Toggle handlers (autotune, store order)
//   - Effects for loading settings/referral data on screen change
// =============================================================================

import { useState, useRef, useEffect } from 'react'
import { fetchAPI, fetchAction } from '../api'
import { track } from '../analytics'

export interface UseSettingsStateOptions {
  screen: string
  currentUserId: string | null
  showToast: (msg: string, type?: 'success' | 'error') => void
  /** Called when loadSettings receives swap_credits_cents from the server */
  onEarningsTotalCents?: (cents: number) => void
  /** Called when loadSettings receives onboarding_flags from the server */
  onOnboardingFlags?: (flags: Record<string, string>) => void
}

export function useSettingsState(options: UseSettingsStateOptions) {
  const { screen, showToast, onEarningsTotalCents, onOnboardingFlags } = options

  // Stable refs for callbacks to avoid stale closures
  const showToastRef = useRef(showToast)
  showToastRef.current = showToast
  const onEarningsTotalCentsRef = useRef(onEarningsTotalCents)
  onEarningsTotalCentsRef.current = onEarningsTotalCents
  const onOnboardingFlagsRef = useRef(onOnboardingFlags)
  onOnboardingFlagsRef.current = onOnboardingFlags

  // --- Settings state ---
  const [settingsFirstName, setSettingsFirstName] = useState('')
  const [settingsLastName, setSettingsLastName] = useState('')
  const [settingsEmail, setSettingsEmail] = useState('')
  const [settingsAddress, setSettingsAddress] = useState('')
  const [placesReady, setPlacesReady] = useState(false)
  const [settingsMembers, setSettingsMembers] = useState<{ name: string }[]>([])
  const [listName, setListName] = useState('')
  const [editingListName, setEditingListName] = useState(false)
  const [listNameDraft, setListNameDraft] = useState('')
  // inviteLoading (returned below) is true while a link is minted or shared.
  const [inviteMinting, setInviteMinting] = useState(false)
  const [inviteSharing, setInviteSharing] = useState(false)
  const sharingRef = useRef(false)
  const [showInviteSheet, setShowInviteSheet] = useState(false)
  // Why the last mint failed. The sheet shows it with Try again: it covers Penny's own message.
  const [inviteError, setInviteError] = useState<string | null>(null)
  // The household join link the invite sheet shows as a QR code and the button
  // shares. Minting one is a server mutation (an invites row, counted against
  // the daily invite limit), so it is minted once when the sheet opens and kept
  // until it has been handed out. mintRef holds the request in flight, so a
  // second open or a tap on the button while it runs sends nothing new.
  // A link belongs to the person who minted it: if someone else signs in on the
  // same page, it is never shown or shared again.
  const [inviteLinkState, setInviteLink] = useState<{ link: string; user: string | null } | null>(null)
  const inviteLinkRef = useRef<{ link: string; at: number; user: string | null } | null>(null)
  const mintRef = useRef<{ user: string | null; promise: Promise<string | null> } | null>(null)
  const inviteUserRef = useRef(options.currentUserId)
  inviteUserRef.current = options.currentUserId
  const inviteLink = inviteLinkState && inviteLinkState.user === options.currentUserId ? inviteLinkState.link : null

  // --- Referral state ---
  const [referralCode, setReferralCode] = useState('')
  const [referralFriends, setReferralFriends] = useState<{ name: string; created_at: string }[]>([])

  // --- Penny configuration state ---
  const [pennySlider, setPennySlider] = useState(35)
  const [pennyAutotune, setPennyAutotune] = useState(true)
  const [storeOrderEnabled, setStoreOrderEnabled] = useState(true)
  // "Show sponsored deals" (penny_deals). On by default (owner decision 2026-12-13).
  const [pennyDeals, setPennyDeals] = useState(true)

  // --- Auto-save refs ---
  const settingsSaveTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const settingsFirstNameRef = useRef(settingsFirstName)
  const settingsLastNameRef = useRef(settingsLastName)
  const settingsEmailRef = useRef(settingsEmail)
  const settingsAddressRef = useRef(settingsAddress)
  settingsFirstNameRef.current = settingsFirstName
  settingsLastNameRef.current = settingsLastName
  settingsEmailRef.current = settingsEmail
  settingsAddressRef.current = settingsAddress
  const settingsSaving = useRef(false)
  const settingsQueued = useRef(false)

  // =========================================================================
  // LOAD SETTINGS
  // =========================================================================

  const loadSettings = () => {
    fetchAPI('/api/settings')
      .then(data => {
        if (data && !Array.isArray(data)) {
          const parts = ((data.name as string) || '').split(' ')
          setSettingsFirstName(parts[0] || '')
          setSettingsLastName(parts.slice(1).join(' '))
          setSettingsEmail((data.email as string) || '')
          setSettingsAddress((data.address as string) || '')
          if (data.google_places_ready) setPlacesReady(true)
          setSettingsMembers((data.household_members as { name: string }[]) || [])
          if (data.penny_slider != null) setPennySlider(data.penny_slider as number)
          if (data.penny_autotune != null) setPennyAutotune(data.penny_autotune as boolean)
          if (data.store_order_enabled != null) setStoreOrderEnabled(data.store_order_enabled as boolean)
          if (data.penny_deals != null) setPennyDeals(data.penny_deals as boolean)
          if (data.swap_credits_cents != null) {
            onEarningsTotalCentsRef.current?.(data.swap_credits_cents as number)
          }
          if (data.list_name != null) setListName(data.list_name as string)
          // Hydrate onboarding flags from server (server is source of truth)
          if (data.onboarding_flags && typeof data.onboarding_flags === 'string') {
            try {
              const flags = JSON.parse(data.onboarding_flags as string) as Record<string, string>
              onOnboardingFlagsRef.current?.(flags)
            } catch { /* ignore parse errors */ }
          }
        }
      })
      .catch(e => console.warn('[load] settings failed:', e))
  }

  // =========================================================================
  // LOAD REFERRAL DATA
  // =========================================================================

  const loadReferralData = () => {
    fetchAPI('/api/referral')
      .then(data => {
        if (data && !Array.isArray(data)) {
          setReferralCode((data.code as string) || '')
          setReferralFriends((data.friends as { name: string; created_at: string }[]) || [])
        }
      })
      .catch(e => console.warn('[load] referral failed:', e))
  }

  // =========================================================================
  // SETTINGS AUTO-SAVE
  // =========================================================================

  const doSettingsSave = async () => {
    if (settingsSaving.current) { settingsQueued.current = true; return }
    settingsSaving.current = true
    try {
      // fetchAPI resolves null on every failure and never rejects, so a failed save
      // looked saved. fetchAction reports { ok, status }. A 401 is the
      // session-expired handler's to announce, so the hook adds no toast for it.
      const r = await fetchAction('/api/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: [settingsFirstNameRef.current.trim(), settingsLastNameRef.current.trim()].filter(Boolean).join(' '), address: settingsAddressRef.current.trim() }),
      })
      if (!r.ok && r.status !== 401) showToastRef.current('Something went wrong. Try again.', 'error')
    } catch { showToastRef.current('Something went wrong. Try again.', 'error') }
    settingsSaving.current = false
    if (settingsQueued.current) { settingsQueued.current = false; doSettingsSave() }
  }

  const handleSettingsAutoSave = () => {
    if (settingsSaveTimer.current) clearTimeout(settingsSaveTimer.current)
    settingsSaveTimer.current = setTimeout(doSettingsSave, 500)
  }

  // =========================================================================
  // INVITE HANDLERS
  // =========================================================================

  // Invites expire after seven days on the server. A link kept longer than a
  // day is not shown again; the next open mints a fresh one.
  const INVITE_LINK_REUSE_MS = 24 * 60 * 60 * 1000

  const keptInviteLink = (): string | null => {
    const kept = inviteLinkRef.current
    if (kept && kept.user === inviteUserRef.current && Date.now() - kept.at < INVITE_LINK_REUSE_MS) return kept.link
    return null
  }

  const forgetInviteLink = () => {
    inviteLinkRef.current = null
    setInviteLink(null)
  }

  // Mint one invite link, or join the request already in flight. Resolves the
  // link, or null after setting inviteError to why there is none.
  const mintInviteLink = (): Promise<string | null> => {
    const user = inviteUserRef.current
    if (mintRef.current && mintRef.current.user === user) return mintRef.current.promise
    setInviteMinting(true)
    setInviteError(null)
    const mint: { user: string | null; promise: Promise<string | null> } = { user, promise: Promise.resolve(null) }
    mint.promise = (async () => {
      try {
        const data = await fetchAPI('/api/settings/invite', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({}),
        })
        if (!data || Array.isArray(data) || !data.link) {
          setInviteError('Couldn\'t create invite link — please try again')
          return null
        }
        // The person changed while this ran: the link is not theirs to see.
        if (inviteUserRef.current !== user) return null
        const link = data.link as string
        inviteLinkRef.current = { link, at: Date.now(), user }
        setInviteLink({ link, user })
        return link
      } catch {
        setInviteError('Couldn\'t connect — check your connection and try again')
        return null
      } finally {
        if (mintRef.current === mint) {
          mintRef.current = null
          setInviteMinting(false)
        }
      }
    })()
    mintRef.current = mint
    return mint.promise
  }

  const handleOpenInviteSheet = () => {
    setShowInviteSheet(true)
    if (keptInviteLink()) return
    if (inviteLinkRef.current) forgetInviteLink()
    void mintInviteLink()
  }

  const handleShareInviteLink = async () => {
    // One share at a time: a second tap while the share sheet is up does nothing.
    if (sharingRef.current) return
    sharingRef.current = true
    setInviteSharing(true)
    try {
      const link = keptInviteLink() ?? await mintInviteLink()
      if (!link) return
      const message = `Join our household shopping list on Groflo! ${link}`
      if (navigator.share) {
        track('invite_shared', { method: 'native_share' })
        try {
          await navigator.share({ title: 'Join my Groflo list', text: message, url: link })
          forgetInviteLink()
          setShowInviteSheet(false)
          return
        } catch { /* fall through */ }
      }
      track('invite_shared', { method: 'clipboard' })
      try {
        await navigator.clipboard.writeText(link)
        showToastRef.current('Invite link copied!')
      } catch {
        window.prompt('Copy this invite link', link)
      }
      // The link has been handed out: the next sheet mints a fresh one.
      forgetInviteLink()
      setShowInviteSheet(false)
    } finally {
      sharingRef.current = false
      setInviteSharing(false)
    }
  }

  // =========================================================================
  // TOGGLE HANDLERS
  // =========================================================================

  // Both toggles flip at once and PATCH. fetchAction never rejects: a failed save
  // arrives as { ok: false }, so that is where the switch rolls back. A 401 is the
  // session-expired handler's to announce, so no rollback toast is added for it.
  const toggleAutotune = () => {
    const next = !pennyAutotune
    setPennyAutotune(next)
    fetchAction('/api/settings', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ penny_autotune: next }),
    }).then(r => {
      if (!r.ok && r.status !== 401) { setPennyAutotune(!next); showToastRef.current('Something went wrong. Try again.', 'error') }
    })
  }

  const toggleStoreOrder = () => {
    const next = !storeOrderEnabled
    setStoreOrderEnabled(next)
    fetchAction('/api/settings', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ store_order_enabled: next }),
    }).then(r => {
      if (!r.ok && r.status !== 401) { setStoreOrderEnabled(!next); showToastRef.current('Something went wrong. Try again.', 'error') }
    })
  }

  const toggleDeals = () => {
    const next = !pennyDeals
    setPennyDeals(next)
    fetchAction('/api/settings', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ penny_deals: next }),
    }).then(r => {
      if (!r.ok && r.status !== 401) { setPennyDeals(!next); showToastRef.current('Something went wrong. Try again.', 'error') }
    })
  }

  // =========================================================================
  // EFFECTS
  // =========================================================================

  // Load settings when entering penny, profile, or share screens
  useEffect(() => {
    if (screen !== 'settings' && screen !== 'profile' && screen !== 'settings-share') return
    loadSettings()
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [screen])

  // Load referral data when entering share screen
  useEffect(() => {
    if (screen !== 'settings-share') return
    loadReferralData()
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [screen])

  return {
    // Settings state
    settingsFirstName, setSettingsFirstName,
    settingsLastName, setSettingsLastName,
    settingsEmail, setSettingsEmail,
    settingsAddress, setSettingsAddress,
    placesReady,
    settingsMembers,
    listName, setListName,
    editingListName, setEditingListName,
    listNameDraft, setListNameDraft,

    // Invite state
    inviteLoading: inviteMinting || inviteSharing,
    inviteLink,
    inviteError,
    showInviteSheet, setShowInviteSheet,

    // Referral state
    referralCode,
    referralFriends,

    // Penny configuration state
    pennySlider, setPennySlider,
    pennyAutotune,
    storeOrderEnabled,
    pennyDeals,

    // Handlers
    loadSettings,
    loadReferralData,
    doSettingsSave,
    handleSettingsAutoSave,
    handleOpenInviteSheet,
    handleShareInviteLink,
    toggleAutotune,
    toggleStoreOrder,
    toggleDeals,
  }
}
