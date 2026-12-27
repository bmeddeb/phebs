import { useEffect, useRef, useState } from 'react'
import {
  accessLost, CONNECTION_NAME, ConnectionError, previewConnection, saveConnection, validExclusions,
  type ConnectionAdmin, type ConnectionEdit, type ConnectionPreview, type ConnectionSource,
  type ManagedConnection, type SavedConnection,
} from '../connectionAdmin'
import { ErrorNotice, StateNotice } from '../components/kit'
import { FONTS, HEADER_LAYOUT, TYPE, focusRing } from '../theme'
import { useEditorStyles } from './useEditorStyles'

type Draft = {
  name: string
  source: string
  watch: boolean
  archived: boolean
  forks: boolean
  patterns: string
}

function draft(row?: ManagedConnection): Draft {
  return { name: row?.name ?? '', source: row?.source ?? '', watch: !!row?.watch,
    archived: !!row?.exclude_archived, forks: !!row?.exclude_forks, patterns: row?.exclude_repos?.join('\n') ?? '' }
}

function binding(row: Draft): ManagedConnection {
  const patterns = row.patterns.split('\n').filter(Boolean)
  return { name: row.name, source: row.source,
    ...(row.watch && { watch: true }), ...(row.archived && { exclude_archived: true }),
    ...(row.forks && { exclude_forks: true }), ...(patterns.length && { exclude_repos: patterns }) }
}

export default function ConnectionEditor({ action, config, current, onSaved, onDenied, reload }: {
  action: ConnectionEdit['action']
  config: ConnectionAdmin
  current?: ManagedConnection
  onSaved: (saved: SavedConnection) => void
  onDenied: () => void
  reload: () => void
}) {
  const { css, panel, heading, label, input, actions, button, primary } = useEditorStyles()
  const [row, setRow] = useState(() => draft(current))
  const [preview, setPreview] = useState<ConnectionPreview>()
  const [confirmation, setConfirmation] = useState('')
  const [error, setError] = useState('')
  const [stale, setStale] = useState(false)
  const [busy, setBusy] = useState<'preview' | 'save'>()
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])

  const source = config.sources.find(item => item.name === row.source)
  const removing = action === 'remove'
  const saving = busy === 'save'
  const readOnly = saving || stale || removing
  const edit: ConnectionEdit = { action, connection: binding(row), version: config.version, edit_token: config.edit_token }
  const collision = action === 'add' && config.connections.some(item => item.name === row.name)
  const validName = CONNECTION_NAME.test(row.name)
  const filtersValid = validExclusions(edit.connection.exclude_repos ?? [])
  const ready = !stale && !busy && !!source && validName && !collision && filtersValid
  const check = css({ display: 'flex', alignItems: 'center', gap: '6px', minHeight: '28px', cursor: readOnly ? 'default' : 'pointer' })

  function change(patch: Partial<Draft>) {
    if (readOnly) return
    pending.current?.abort()
    pending.current = null
    setBusy(undefined)
    setError('')
    setPreview(undefined)
    setConfirmation('')
    setRow({ ...row, ...patch })
  }

  async function submit(intent: 'preview' | 'save') {
    if (pending.current || !ready) return
    if (intent === 'save' && (!preview || (removing && confirmation !== row.name))) return
    const controller = new AbortController()
    const { signal } = controller
    pending.current = controller
    setBusy(intent)
    setError('')
    try {
      if (intent === 'save') {
        const result = await saveConnection({ ...edit, preview_token: preview?.preview_token,
          ...(removing && { confirm_remove: confirmation }) }, signal)
        if (!signal.aborted) onSaved(result)
      } else {
        setPreview(undefined)
        setConfirmation('')
        const result = await previewConnection(edit, config.cleanup_orphans, signal)
        if (!signal.aborted) setPreview(result)
      }
    } catch (cause) {
      if (signal.aborted) return
      setPreview(undefined)
      if (accessLost(cause)) onDenied()
      else if (intent === 'save' && (!(cause instanceof ConnectionError) || cause.status >= 500)) {
        setStale(true)
        setError('The save could not be confirmed. Copy your edits and reload to check the active configuration.')
      } else if (cause instanceof ConnectionError && cause.status < 500) {
        setStale(cause.status === 409)
        setError(cause.message)
      } else setError('Could not preview discovery. Check the approved source and try again.')
    } finally {
      if (!signal.aborted) {
        pending.current = null
        setBusy(undefined)
      }
    }
  }

  return (
    <div className={css({
      display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: '16px', alignItems: 'start',
      '@media screen and (max-width: 900px)': { gridTemplateColumns: 'minmax(0, 1fr)' },
    })}>
      <form className={panel} onSubmit={event => { event.preventDefault(); void submit('preview') }}>
        <div className={actions}>
          <h2 className={heading}>{removing ? 'Current connection' : 'Connection draft'}</h2>
          <span className={css({ ...TYPE.small, marginLeft: 'auto' })}>Configuration v{config.version}</span>
        </div>
        <label className={label}>Connection name
          <input className={input} autoComplete="off" spellCheck={false} required maxLength={64}
            disabled={readOnly || !!current} value={row.name} onChange={event => change({ name: event.target.value })}
            aria-describedby={!current ? 'connection-rules' : undefined} aria-invalid={collision || (!!row.name && !validName)} />
        </label>
        {!current && <div id="connection-rules" className={css(TYPE.small)} role="status">
          {collision ? 'That connection already exists. Choose a unique name.' : 'Use up to 64 lowercase letters, digits or hyphens. The name stays fixed after creation.'}
        </div>}
        <label className={label}>Approved source
          <select className={input} disabled={readOnly} required value={row.source}
            onChange={event => change({ ...draft(), name: row.name, source: event.target.value })}>
            <option value="" disabled>Select a source</option>
            {config.sources.map(item => <option key={item.name} value={item.name}>{item.name} · {item.type}</option>)}
          </select>
        </label>
        {source && <SourceDetails source={source} />}
        {source?.local && <label className={check}>
          <input type="checkbox" disabled={readOnly} checked={row.watch} onChange={e => change({ watch: e.target.checked })} />
          Watch for local branch and tag changes
        </label>}
        {source && source.type !== 'git' && <>
          <div className={actions}>
            <label className={check}>
              <input type="checkbox" disabled={readOnly || source.exclude_archived} checked={row.archived || source.exclude_archived}
                onChange={e => change({ archived: e.target.checked })} /> Exclude archived repositories
            </label>
            <label className={check}>
              <input type="checkbox" disabled={readOnly || source.exclude_forks} checked={row.forks || source.exclude_forks}
                onChange={e => change({ forks: e.target.checked })} /> Exclude forks
            </label>
          </div>
          <label className={label}>Additional repository exclusions
            <textarea className={input} rows={3} disabled={readOnly} spellCheck={false} placeholder="org/legacy-*"
              value={row.patterns} onChange={event => change({ patterns: event.target.value })} aria-invalid={!filtersValid}
              aria-describedby="exclusion-rules" />
          </label>
          <div id="exclusion-rules" role="status" className={css(TYPE.small)}>
            {filtersValid ? 'One glob per line. Up to 32 patterns of 256 bytes each.' : 'Use up to 32 patterns of 256 bytes each. Omit dollar signs and control characters.'}
          </div>
        </>}
        <div className={actions}>
          <button type="submit" className={primary} disabled={!ready}>{busy === 'preview' ? 'Discovering…' : 'Preview changes'}</button>
          <button type="button" className={button} disabled={saving} onClick={reload}>Reload draft</button>
        </div>
        {error && <ErrorNotice>{error}</ErrorNotice>}
      </form>
      {preview && source
        ? <section className={panel}>
          <Impact preview={preview} type={source.type} />
          {removing && <label className={label}>Type {row.name} to confirm removal
            <input className={input} autoComplete="off" spellCheck={false} disabled={saving}
              value={confirmation} onChange={e => setConfirmation(e.target.value)} />
          </label>}
          <div className={actions}>
            <button type="button" className={primary} disabled={!ready || (removing && confirmation !== row.name)}
              onClick={() => void submit('save')}>{saving ? 'Saving…' : removing ? 'Remove connection' : 'Save connection'}</button>
          </div>
        </section>
        : <StateNotice tone="neutral" title="Before you save">
          <div role="status">{busy === 'preview' ? 'Checking discovery and repository ownership…'
            : 'Preview the affected repositories, watcher changes and cleanup policy. Saving applies the change to the running server.'}</div>
        </StateNotice>}
    </div>
  )
}

function SourceDetails({ source }: { source: ConnectionSource }) {
  const { css, tok } = useEditorStyles()
  const excluded = [source.exclude_archived && 'archived', source.exclude_forks && 'forks', ...source.exclude_repos].filter(Boolean)
  return <div className={css({ ...TYPE.small, display: 'grid', gap: '4px', backgroundColor: tok.bandBg, padding: '10px 12px' })}>
    <code className={css({ color: tok.textPrimary })}>{source.target}</code>
    {source.authenticated && <div>Credential alias <code>{source.name}</code></div>}
    {!!source.scope.length && <div>Discovery scope · <code>{source.scope.join(', ')}</code></div>}
    {!!excluded.length && <div>Always excluded · <code>{excluded.join(', ')}</code></div>}
  </div>
}

function Impact({ preview, type }: { preview: ConnectionPreview; type: ConnectionSource['type'] }) {
  const { css, tok, heading } = useEditorStyles()
  const title = useRef<HTMLHeadingElement>(null)
  useEffect(() => { title.current?.focus() }, [])
  const watcher = {
    start: 'Start local watcher', stop: 'Stop local watcher', restart: 'Restart local watcher', unchanged: 'No watcher change',
  }[preview.watcher]
  const groups = [
    ...(preview.action === 'remove' ? [] : [{ label: type === 'git' ? 'Configured repository' : 'Discovered after filters', repos: preview.discovered }]),
    { label: 'Kept by other connections', repos: preview.shared },
    { label: 'Losing their last connection', repos: preview.released },
  ]
  return <>
    <h2 ref={title} tabIndex={-1} className={heading}>Change preview · <code>{preview.name}</code></h2>
    <div>{watcher}. Preview expires in five minutes.</div>
    {preview.action !== 'remove' && <div className={css(TYPE.small)}>
      {type === 'git' ? 'Git preview uses the configured identity. The sync job checks access.' : 'Discovery lists the code host now. Membership can change before synchronization.'}
    </div>}
    {groups.map(({ label, repos }) => (
      <details key={label} open={repos.length > 0 && repos.length <= 5}>
        <summary className={css({ cursor: 'pointer', ':focus-visible': focusRing(tok) })}>{label} · {repos.length}</summary>
        {repos.length
          ? <pre tabIndex={0} className={css({ ...TYPE.small, fontFamily: FONTS.MONO, whiteSpace: 'pre-wrap', maxHeight: '200px', overflow: 'auto',
            scrollMarginTop: HEADER_LAYOUT.narrowHeight, ':focus-visible': focusRing(tok) })}>{repos.join('\n')}</pre>
          : <div>No repositories in this group.</div>}
      </details>
    ))}
    <StateNotice tone={preview.cleanup_orphans && preview.released.length ? 'amber' : 'neutral'}>
      {preview.cleanup_orphans
        ? 'Cleanup is enabled. Phebs removes unclaimed repositories and their indexes after discovery confirms ownership.'
        : 'Cleanup is disabled. Unclaimed repositories may remain searchable.'}
      {' '}Shared repositories stay available through their other connections.
    </StateNotice>
  </>
}
