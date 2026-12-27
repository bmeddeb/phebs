import { useCallback, useEffect, useRef, useState } from 'react'
import {
  accessLost, fetchConnections, fetchDiscoveryStatus, MAX_CONNECTIONS,
  type ConnectionAdmin, type SavedConnection,
} from '../connectionAdmin'
import { EmptyState, ErrorNotice, LoadingBlock, StateNotice } from '../components/kit'
import { href, replaceRoute } from '../router'
import { DENSITY, FONTS, TYPE, focusRing, useDensity } from '../theme'
import { useCopy } from '../useCopy'
import ConnectionEditor from './ConnectionEditor'
import { useEditorStyles } from './useEditorStyles'

const path = '/repos/connections'

export default function ConnectionsPage({ params }: { params: URLSearchParams }) {
  const { css, tok } = useEditorStyles()
  const [saved, setSaved] = useState<SavedConnection>()
  const clearSaved = useCallback(() => setSaved(undefined), [])
  const [attempt, setAttempt] = useState(0)
  const action = params.get('action')
  const name = params.get('name')
  const title = useRef<HTMLHeadingElement>(null)

  useEffect(() => {
    title.current?.focus()
    if (action) setSaved(undefined)
  }, [action, name, attempt])

  function onSaved(result: SavedConnection) {
    setSaved(result)
    replaceRoute(path)
  }

  return (
    <section aria-labelledby="connection-title" className={css({
      display: 'grid', gap: '16px', maxWidth: '1100px', ...TYPE.body, color: tok.textSecondary, overflowWrap: 'anywhere',
    })}>
      <a href={href(action ? path : '/repos')} className={css({ justifySelf: 'start', color: tok.selectedText, ':focus-visible': focusRing(tok) })}>
        {action ? '← Connections' : '← Repositories'}
      </a>
      <h1 id="connection-title" tabIndex={-1} ref={title} className={css({ ...TYPE.display, margin: 0, color: tok.textPrimary })}>
        {action === 'add' ? 'Add connection' : action === 'edit' ? 'Edit connection' : action === 'remove' ? 'Remove connection' : 'Manage connections'}
      </h1>
      {saved && !action && <SaveOutcome saved={saved} />}
      <ConnectionView key={JSON.stringify([action, name, attempt])} action={action} name={name}
        reload={() => setAttempt(value => value + 1)} onSaved={onSaved} onDenied={clearSaved} />
    </section>
  )
}

// Navigation and explicit reload both discard the previous version and its
// edit token. Refreshing discovery status never changes an open draft.
function ConnectionView({ action, name, reload, onSaved, onDenied }: {
  action: string | null
  name: string | null
  reload: () => void
  onSaved: (saved: SavedConnection) => void
  onDenied: () => void
}) {
  const [config, setConfig] = useState<ConnectionAdmin>()
  const [error, setError] = useState('')
  const denied = useCallback(() => {
    setConfig(undefined)
    setError('Connection management requires administrator access and operator approval.')
    onDenied()
  }, [onDenied])

  useEffect(() => {
    const controller = new AbortController()
    fetchConnections(controller.signal).then(data => {
      if (!controller.signal.aborted) setConfig(data)
    }).catch(cause => {
      if (controller.signal.aborted) return
      if (accessLost(cause)) denied()
      else setError('Could not verify the current connections. Check your access and try again.')
    })
    return () => controller.abort()
  }, [denied])

  if (error) return <ErrorNotice onRetry={reload}>{error}</ErrorNotice>
  if (!config) return <LoadingBlock label="Loading connections…" />
  if (!action && !name) return <ConnectionList config={config} reload={reload} onDenied={denied} />
  const existing = config.connections.find(row => row.name === name)
  if ((action === 'add' && !name && config.connections.length < MAX_CONNECTIONS) ||
      ((action === 'edit' || action === 'remove') && existing)) {
    return <ConnectionEditor action={action} config={config} current={existing} onSaved={onSaved} reload={reload} onDenied={denied} />
  }
  return <ErrorNotice>This connection or action is unavailable. <a href={href(path)}>Check current connections</a>.</ErrorNotice>
}

function ConnectionList({ config, reload, onDenied }: { config: ConnectionAdmin; reload: () => void; onDenied: () => void }) {
  const { css, tok, heading, actions, button, primary, panel } = useEditorStyles()
  const space = DENSITY[useDensity().density]
  const [copyState, copy] = useCopy(config.yaml)
  const link = css({ color: tok.selectedText, textUnderlineOffset: '3px', ':focus-visible': focusRing(tok) })
  const cell = css({ textAlign: 'left', padding: space.cellPadY + ' 8px ' + space.cellPadY + ' 0', borderBottom: `1px solid ${tok.innerSep}` })
  const sources = new Map(config.sources.map(source => [source.name, source]))
  return (
    <>
      <section className={panel}>
        <div className={actions}>
          <h2 className={heading}>Managed connections · {config.connections.length}</h2>
          <span className={css({ ...TYPE.small, marginRight: 'auto' })}>Configuration v{config.version}</span>
          <button type="button" className={button} onClick={reload}>Reload</button>
          {config.connections.length < MAX_CONNECTIONS
            ? <a className={primary} href={href(path, { action: 'add' })}>Add connection</a>
            : <span role="status">Limit of {MAX_CONNECTIONS} connections reached.</span>}
        </div>
        {config.connections.length ? (
          <table className={css({ width: '100%', tableLayout: 'fixed', borderCollapse: 'collapse', ...TYPE.small })}>
            <thead>
              <tr>{['Connection', 'Approved source', 'Actions'].map(label => <th key={label} scope="col" className={cell}>{label}</th>)}</tr>
            </thead>
            <tbody>
              {config.connections.map(row => {
                const source = sources.get(row.source)!
                return (
                  <tr key={row.name}>
                    <th scope="row" className={cell}><code>{row.name}</code></th>
                    <td className={cell}>
                      <code>{row.source}</code>
                      <div>{source.type}{source.local && (row.watch ? ' · Watching' : ' · Watch off')}</div>
                    </td>
                    <td className={cell}>
                      <div className={actions}>
                        <a aria-label={`Edit ${row.name}`} className={link} href={href(path, { action: 'edit', name: row.name })}>Edit</a>
                        <a aria-label={`Remove ${row.name}`} className={link} href={href(path, { action: 'remove', name: row.name })}>Remove</a>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        ) : <EmptyState title="No browser-managed connections" detail="Add a connection using a source approved by your operator." />}
        <div className={css(TYPE.small)}>YAML-owned connections stay in the server file and are omitted here.</div>
        {config.yaml && <details>
          <summary className={css({ ...TYPE.small, cursor: 'pointer', ':focus-visible': focusRing(tok) })}>Export current connections as YAML</summary>
          <p>Place the exported <code>bindings</code> under <code>managed_connections</code>. Keep the approved sources and disable browser management before restarting with the exported names.</p>
          <pre className={css({ ...TYPE.small, whiteSpace: 'pre-wrap', fontFamily: FONTS.MONO, backgroundColor: tok.fill, color: tok.textPrimary, padding: '12px' })}>{config.yaml}</pre>
          <button type="button" className={button} onClick={() => void copy(config.yaml)}>{copyState === 'done' ? 'Copied' : 'Copy YAML'}</button>
          {copyState === 'failed' && <ErrorNotice>Clipboard unavailable. Select and copy the YAML above.</ErrorNotice>}
        </details>}
      </section>
      <DiscoveryStatus version={config.version} onDenied={onDenied} />
    </>
  )
}

function SaveOutcome({ saved }: { saved: SavedConnection }) {
  const message = {
    scheduled: 'Discovery entered the queue. Check repository status for indexing progress.',
    deferred: 'Queue submission was deferred. The server will retry automatically.',
    retiring: 'The server will reconcile repository ownership and apply the orphan cleanup policy.',
    configured: 'The binding changed. The effective connection stayed the same, so no sync was needed.',
    unchanged: 'The connection was already current.',
  }[saved.scheduling]
  return <div role="status">
    <StateNotice tone={saved.scheduling === 'deferred' || saved.durability_uncertain ? 'amber' : 'green'}
      title={<><code>{saved.name}</code> · {saved.action === 'remove' ? 'Removed' : 'Saved'} in configuration v{saved.version}</>}>
      {message}
    </StateNotice>
    {saved.durability_uncertain && <ErrorNotice>Disk durability is uncertain. Verify the managed connections before restarting.</ErrorNotice>}
  </div>
}

function DiscoveryStatus({ version, onDenied }: { version: number; onDenied: () => void }) {
  const { css, heading, actions, button, panel } = useEditorStyles()
  const [attempt, setAttempt] = useState(0)
  const [status, setStatus] = useState<Awaited<ReturnType<typeof fetchDiscoveryStatus>>>()
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    fetchDiscoveryStatus(controller.signal).then(next => {
      if (!controller.signal.aborted) setStatus(next)
    }).catch(cause => {
      if (controller.signal.aborted) return
      if (accessLost(cause)) onDenied()
      else setFailed(true)
    })
    return () => controller.abort()
  }, [attempt, onDenied])

  function refresh() {
    setStatus(undefined)
    setFailed(false)
    setAttempt(value => value + 1)
  }

  return (
    <section className={panel}>
      <div className={actions}>
        <h2 className={heading}>Discovery across all connections</h2>
        <button type="button" className={button} onClick={refresh} disabled={!status && !failed}>Refresh status</button>
      </div>
      {failed ? <ErrorNotice>Discovery status is unavailable. Refresh status to try again.</ErrorNotice>
        : !status ? <LoadingBlock label="Checking discovery…" />
        : <div role="status">
          {status.version !== version && <StateNotice tone="amber">The server configuration changed. Reload the connection list.</StateNotice>}
          <div>{status.running ? 'Discovery running' : 'No discovery running'} · {status.pending} pending · {status.retries} awaiting queue retry</div>
          {status.failed > 0 && <ErrorNotice>{status.failed} pending discoveries failed. Check the source and its credentials.</ErrorNotice>}
          <div className={css(TYPE.small)}>Retirement {status.retirement} · Orphan cleanup {status.cleanup.replaceAll('_', ' ')} · {status.cleanupRetries} cleanup retries</div>
        </div>}
    </section>
  )
}
