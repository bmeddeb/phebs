import { useEffect, useRef, useState } from 'react'
import { useStyletron } from 'baseui'
import {
  fetchRepoRevisions, MAX_EXTRA_REVISIONS, previewRepoRevisions, RevisionError, validRevisionIndex,
  type RepoRevisions, type RepoStatus, type RevisionMapping,
} from '../api'
import { ErrorNotice, LoadingBlock } from '../components/kit'
import { FONTS, TYPE, focusRing, usePhebsTokens } from '../theme'
import { useCopy } from '../useCopy'

const branchPrefix = 'refs/heads/'
const tagPrefix = 'refs/tags/'

function useEditorStyles() {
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

// Mount by exact repository name. Only an explicit reload should replace the
// draft when a fresh index status arrives on the three-second poll.
export default function RevisionEditor({ repo }: { repo: RepoStatus }) {
  const { css, tok } = useEditorStyles()
  const [attempt, setAttempt] = useState(0)
  const [config, setConfig] = useState<RepoRevisions>()
  const [error, setError] = useState('')
  const title = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    title.current?.focus()
    const controller = new AbortController()
    fetchRepoRevisions(repo.name, controller.signal).then(result => {
      if (!controller.signal.aborted) setConfig(result)
    }).catch(cause => {
      if (!controller.signal.aborted) setError(cause instanceof Error ? cause.message : 'Could not load revisions.')
    })
    return () => controller.abort()
  }, [repo.name, attempt])

  function reload() {
    setConfig(undefined)
    setError('')
    setAttempt(value => value + 1)
  }

  return (
    <section aria-labelledby="revision-title" className={css({
      maxWidth: '1200px', marginTop: '16px', color: tok.textSecondary, overflowWrap: 'anywhere', ...TYPE.body,
    })}>
      <h1 id="revision-title" tabIndex={-1} ref={title} className={css({ ...TYPE.display, margin: 0, color: tok.textPrimary })}>
        Edit revisions
      </h1>
      <div className={css({ fontFamily: FONTS.MONO, margin: '4px 0 18px' })}>{repo.name}</div>
      {error ? <ErrorNotice onRetry={reload}>{error}</ErrorNotice>
        : !config ? <LoadingBlock label="Loading configured revisions…" />
        : <div className={css({
          display: 'grid', gridTemplateColumns: 'minmax(0, 1.15fr) minmax(0, 1fr)', gap: '16px', alignItems: 'start',
          '@media screen and (max-width: 1000px)': { gridTemplateColumns: 'minmax(0, 1fr)' },
        })}>
          <Draft config={config} reload={reload} onDenied={message => { setConfig(undefined); setError(message) }} />
          <Comparison repo={repo} config={config} />
        </div>}
    </section>
  )
}

function Comparison({ repo, config }: { repo: RepoStatus; config: RepoRevisions }) {
  const { css, tok, panel, heading } = useEditorStyles()
  if (!validRevisionIndex(repo)) {
    return <ErrorNotice>Indexed revisions are inconsistent. Retrying on the next status refresh.</ErrorNotice>
  }
  const configured = new Map(config.revisions.map(row => [row.selector, row.ref]))
  const indexed = new Map(repo.indexed_revisions?.map(row => [row.selector, row]))
  const selectors = new Set(['HEAD', ...configured.keys(), ...indexed.keys()])
  const cell = css({
    borderTop: `1px solid ${tok.cardBorder}`, textAlign: 'left', verticalAlign: 'top',
    padding: '9px 6px 9px 0', fontFamily: FONTS.MONO, ...TYPE.small,
  })
  return (
    <section className={panel}>
      <h2 className={heading}>Configuration v{config.version} and latest index</h2>
      <table className={css({ width: '100%', borderCollapse: 'collapse', tableLayout: 'fixed', ...TYPE.small })}>
        <thead><tr>
          {['Selector', 'Configured', 'Indexed'].map((label, i) => (
            <th scope="col" key={label} className={css({ textAlign: 'left', width: i ? '38%' : '24%', paddingBottom: '8px' })}>{label}</th>
          ))}
        </tr></thead>
        <tbody>
          {[...selectors].map(selector => {
            const row = indexed.get(selector)
            const ref = row?.branch.startsWith(tagPrefix) ? row.branch.replace(/\^\{commit\}$/, '') : row?.branch
            const commit = row?.commit ?? (selector === 'HEAD' ? repo.indexed_commit_hash : undefined)
            return (
              <tr key={selector}>
                <th scope="row" className={cell}>{selector}</th>
                <td className={cell}>{selector === 'HEAD' ? 'Default' : displayRef(configured.get(selector))}</td>
                <td className={cell}>
                  {ref && selector !== 'HEAD' && <div>{displayRef(ref)}</div>}
                  {commit ? <span title={commit} className={css({ color: tok.textTertiary })}>{commit.slice(0, 8)}</span> : 'Not indexed'}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
      <div className={css(TYPE.small)}>Indexed revisions refresh automatically. Reload the draft to read the latest configuration.</div>
    </section>
  )
}

function displayRef(ref?: string) {
  if (!ref) return 'None'
  const prefix = ref.startsWith(tagPrefix) ? tagPrefix : branchPrefix
  return <>{prefix}<wbr />{ref.slice(prefix.length)}</>
}

type DraftRow = RevisionMapping & { id: number }

function Draft({ config, reload, onDenied }: {
  config: RepoRevisions
  reload: () => void
  onDenied: (message: string) => void
}) {
  const { css, tok, panel, actions, button, primary, heading, label, input } = useEditorStyles()
  const [rows, setRows] = useState<DraftRow[]>(() => config.revisions.map((row, id) => ({ ...row, id })))
  const nextID = useRef(rows.length)
  const focusNew = useRef<number | null>(null)
  const addButton = useRef<HTMLButtonElement>(null)
  const [yaml, setYAML] = useState<string>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])

  function edit(next: DraftRow[]) {
    pending.current?.abort()
    setBusy(false)
    setYAML(undefined)
    setError('')
    setRows(next)
  }

  function change(id: number, patch: Partial<RevisionMapping>) {
    edit(rows.map(row => row.id === id ? { ...row, ...patch } : row))
  }

  async function preview() {
    pending.current?.abort()
    const controller = new AbortController()
    pending.current = controller
    setBusy(true)
    setYAML(undefined)
    setError('')
    try {
      const revisions = rows.map(({ selector, ref }) => ({ selector, ref }))
      const fragment = await previewRepoRevisions({ ...config, revisions }, controller.signal)
      if (!controller.signal.aborted) setYAML(fragment)
    } catch (cause) {
      if (controller.signal.aborted) return
      if (cause instanceof RevisionError && [401, 403, 404].includes(cause.status)) onDenied(cause.message)
      else setError(cause instanceof Error ? cause.message : 'Could not check this draft.')
    } finally {
      if (!controller.signal.aborted) setBusy(false)
    }
  }

  return (
    <form className={panel} onSubmit={event => { event.preventDefault(); void preview() }}>
      <div className={actions}>
        <h2 className={heading}>Revision draft</h2>
        <span className={css({ ...TYPE.small, marginLeft: 'auto' })}>{rows.length} of {MAX_EXTRA_REVISIONS} additional revisions</span>
      </div>
      <div>
        Choose a selector for each branch or tag, then search with <code>rev:selector</code>.
        {' '}<code>HEAD</code> is always included. Previewing YAML leaves the configuration unchanged.
      </div>
      {rows.map(({ id, selector, ref }, index) => {
        const tag = ref.startsWith(tagPrefix)
        const prefix = tag ? tagPrefix : branchPrefix
        const name = ref.slice(prefix.length)
        return (
          <div key={id} className={css({
            display: 'grid', alignItems: 'end', gridTemplateColumns: 'minmax(0, 1fr) 100px minmax(0, 1.5fr) auto',
            gap: '8px', borderTop: `1px solid ${tok.innerSep}`, paddingTop: '10px',
            '@media screen and (max-width: 600px)': { gridTemplateColumns: 'minmax(0, 1fr) 104px' },
          })}>
            <label className={label}>Selector
              <input aria-label={`Selector ${index + 1}`} className={input} value={selector} placeholder="stable"
                ref={node => { if (node && focusNew.current === id) { node.focus(); focusNew.current = null } }}
                required spellCheck={false} autoComplete="off" onChange={e => change(id, { selector: e.target.value })} />
            </label>
            <label className={label}>Type
              <select aria-label={`Type ${index + 1}`} className={input} value={tag ? 'tag' : 'branch'}
                onChange={e => change(id, { ref: (e.target.value === 'tag' ? tagPrefix : branchPrefix) + name })}>
                <option value="branch">Branch</option>
                <option value="tag">Tag</option>
              </select>
            </label>
            <label className={label}>Name
              <input aria-label={`Name ${index + 1}`} className={input} value={name} placeholder={tag ? 'v1.0' : 'release/1'}
                required spellCheck={false} autoComplete="off" onChange={e => change(id, { ref: prefix + e.target.value })} />
            </label>
            <button type="button" aria-label={`Remove revision ${index + 1}`} className={button}
              onClick={() => {
                edit(rows.filter(row => row.id !== id))
                const adjacent = rows[index + 1] ?? rows[index - 1]
                if (adjacent) focusNew.current = adjacent.id
                else addButton.current?.focus()
              }}>Remove</button>
          </div>
        )
      })}
      <div className={actions}>
        <button type="button" className={button} ref={addButton} disabled={rows.length >= MAX_EXTRA_REVISIONS}
          onClick={() => {
            const id = nextID.current++
            focusNew.current = id
            edit([...rows, { selector: '', ref: branchPrefix, id }])
          }}>Add revision</button>
        <button type="button" className={button} onClick={reload}>Reload draft</button>
        <button type="submit" className={primary} disabled={busy || (!rows.length && !config.revisions.length)}>
          {busy ? 'Checking…' : 'Preview YAML'}
        </button>
      </div>
      {error && <ErrorNotice>{error}</ErrorNotice>}
      {yaml !== undefined && <Preview yaml={yaml} />}
    </form>
  )
}

function Preview({ yaml }: { yaml: string }) {
  const { css, tok, heading, actions, button } = useEditorStyles()
  const [state, copy] = useCopy(yaml)
  return (
    <section aria-live="polite" className={css({ display: 'grid', gap: '10px', minWidth: 0, borderTop: `1px solid ${tok.cardBorder}`, paddingTop: '14px' })}>
      {yaml ? <>
        <div className={actions}>
          <h3 className={heading}>YAML preview</h3>
          <button type="button" className={button} onClick={() => void copy(yaml)}>{state === 'done' ? 'Copied' : 'Copy YAML'}</button>
        </div>
        <div>Add or replace only this repository’s entry under <code>revisions:</code>. Match the file’s indentation.</div>
        <pre className={css({ ...TYPE.small, fontFamily: FONTS.MONO, whiteSpace: 'pre-wrap', margin: 0, padding: '12px', backgroundColor: tok.fill, color: tok.textPrimary })}>{yaml}</pre>
        {state === 'failed' && <ErrorNotice>Clipboard unavailable. Select and copy the YAML above.</ErrorNotice>}
      </> : <div>Remove this repository’s entry under <code>revisions:</code> to keep only <code>HEAD</code>.</div>}
      <div>For a reloadable <code>-config</code> file, send <code>SIGHUP</code> and check <a className={css({ color: tok.selectedText })} href="/api/reload-status" target="_blank" rel="noopener noreferrer">reload status</a>.
        {' '}Preview checks the mapping syntax. Indexing checks whether the refs resolve.
      </div>
    </section>
  )
}
