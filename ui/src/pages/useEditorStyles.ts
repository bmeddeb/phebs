import { useStyletron } from 'baseui'
import { FONTS, TYPE, focusRing, usePhebsTokens } from '../theme'

export function useEditorStyles() {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const control = {
    ...TYPE.small, fontWeight: 600, padding: '7px 12px', borderRadius: '6px', border: 'none',
    cursor: 'pointer', ':focus-visible': focusRing(tok), ':disabled': { opacity: 0.6, cursor: 'default' },
  }
  return {
    css, tok,
    button: css({ ...control, backgroundColor: tok.fill, color: tok.textPrimary, ':hover': { backgroundColor: tok.kbdBorder } }),
    primary: css({ ...control, backgroundColor: tok.textPrimary, color: tok.pageBg }),
    actions: css({ display: 'flex', flexWrap: 'wrap', gap: '8px', alignItems: 'center' }),
    heading: css({ ...TYPE.heading, color: tok.textPrimary, margin: 0 }),
    panel: css({ minWidth: 0, border: `1px solid ${tok.cardBorder}`, borderRadius: '8px', padding: '16px', display: 'grid', gap: '14px' }),
    input: css({
      ...TYPE.body, color: tok.textPrimary, fontFamily: FONTS.MONO, width: '100%', minWidth: 0,
      padding: '7px 8px', border: `1px solid ${tok.gutter}`, borderRadius: '5px', boxSizing: 'border-box',
      backgroundColor: tok.pageBg, ':focus-visible': focusRing(tok),
    }),
    label: css({ display: 'grid', minWidth: 0, gap: '4px', ...TYPE.small, fontWeight: 500 }),
  }
}
