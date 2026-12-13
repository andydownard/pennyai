// A switch with a 44 x 44 px hit area around the 44 x 24 px track, and a spoken name
// (FIX_LIST row 44). The click stops here, so a row that is also clickable does not
// toggle a second time.
export function ToggleSwitch({ value, onChange, label }: { value: boolean; onChange: () => void; label: string }) {
  return (
    <button
      role="switch"
      aria-checked={value}
      aria-label={label}
      onClick={e => { e.stopPropagation(); onChange() }}
      style={{
        width: '44px', height: '44px', border: 'none', cursor: 'pointer', background: 'transparent',
        padding: 0, flexShrink: 0, display: 'flex', alignItems: 'center',
      }}
    >
      <span aria-hidden="true" style={{
        width: '44px', height: '24px', borderRadius: '12px', position: 'relative', transition: 'background-color 0.2s',
        backgroundColor: value ? 'var(--brand)' : 'var(--border)',
      }}>
        <span style={{
          position: 'absolute', top: '2px', left: value ? '22px' : '2px',
          width: '20px', height: '20px', borderRadius: '50%', backgroundColor: '#fff',
          transition: 'left 0.2s', boxShadow: '0 1px 3px rgba(0,0,0,0.2)',
        }} />
      </span>
    </button>
  )
}
