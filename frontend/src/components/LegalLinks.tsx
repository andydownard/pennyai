import { FONT, FONT_2XS } from '../styles'

export function LegalLinks() {
  return (
    <>
      <a
        href="https://groflo.io"
        target="_blank"
        rel="noopener noreferrer"
        style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', textDecoration: 'none', marginTop: '48px' }}
      >
        Penny by <span style={{ fontWeight: 600 }}>Groflo</span>
      </a>
      {/* No opacity here: it took --text-secondary below 4.5:1. The underline marks these as links without colour. */}
      <div style={{ fontFamily: FONT, fontSize: FONT_2XS, color: 'var(--text-secondary)', marginTop: '12px' }}>
        <a href="/privacy" target="_blank" rel="noopener noreferrer" style={{ color: 'var(--text-secondary)', textDecoration: 'underline' }}>Privacy</a>
        {' · '}
        <a href="/terms" target="_blank" rel="noopener noreferrer" style={{ color: 'var(--text-secondary)', textDecoration: 'underline' }}>Terms</a>
      </div>
    </>
  )
}
