import { useEffect, useRef, useState } from 'react'
import { useStyletron } from 'baseui'
import {
  fetchRepoRevisions, MAX_EXTRA_REVISIONS, previewRepoRevisions, RevisionError,
  sameRevisionMappings, saveRepoRevisions, validRevisionIndex,
  type RepoRevisions, type RepoStatus, type RevisionMapping, type SavedRepoRevisions,
} from '../api'
import { ErrorNotice, LoadingBlock, StateNotice } from '../components/kit'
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
          <Draft config={config} reload={reload} onSaved={setConfig} onDenied={message => { setConfig(undefined); setError(message) }} />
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
      <IndexStatus repo={repo} />
      <div className={css(TYPE.small)}>Indexed revisions refresh automatically. Reload the draft to read the latest configuration.</div>
    </section>
  )
}

function IndexStatus({ repo }: { repo: RepoStatus }) {
  if (repo.last_index_job_state === 'unavailable') return <div role="status">Index job status is unavailable.</div>
  const status = repo.last_index_job?.status
  if (status === 'failed') {
    return <ErrorNotice>The latest index job failed. Check the branch or tag names and the job details on Repos.</ErrorNotice>
  }
  if (status === 'pending' || status === 'claimed' || status === 'running' || status === 'canceled') {
    return <div role="status">The latest index job is {status}.</div>
  }
  return null
}

function displayRef(ref?: string) {
  if (!ref) return 'None'
  const prefix = ref.startsWith(tagPrefix) ? tagPrefix : branchPrefix
  return <>{prefix}<wbr />{ref.slice(prefix.length)}</>
}

type DraftRow = RevisionMapping & { id: number }

function Draft({ config, reload, onSaved, onDenied }: {
  config: RepoRevisions
  reload: () => void
  onSaved: (saved: RepoRevisions) => void
  onDenied: (message: string) => void
}) {
  const { css, tok, panel, actions, button, primary, heading, label, input } = useEditorStyles()
  const [rows, setRows] = useState<DraftRow[]>(() => config.revisions.map((row, id) => ({ ...row, id })))
  const nextID = useRef(rows.length)
  const focusNew = useRef<number | null>(null)
  const addButton = useRef<HTMLButtonElement>(null)
  const [yaml, setYAML] = useState<string>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState<'save' | 'preview'>()
  const [saved, setSaved] = useState<SavedRepoRevisions>()
  const saving = busy === 'save'
  const managed = !!config.edit_token
  const dirty = !sameRevisionMappings(rows, config.revisions)
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])

  function edit(next: DraftRow[]) {
    if (saving) return
    pending.current?.abort()
    pending.current = null
    setBusy(undefined)
    setSaved(undefined)
    setYAML(undefined)
    setError('')
    setRows(next)
  }

  function change(id: number, patch: Partial<RevisionMapping>) {
    edit(rows.map(row => row.id === id ? { ...row, ...patch } : row))
  }

  async function submit(action: 'save' | 'preview') {
    if (pending.current) return
    const { repo, version, edit_token } = config
    const controller = new AbortController()
    pending.current = controller
    setBusy(action)
    setYAML(undefined)
    setError('')
    try {
      const revisions = rows.map(({ selector, ref }) => ({ selector, ref }))
      if (action === 'save') {
        if (!edit_token || !dirty) return
        const result = await saveRepoRevisions({ repo, version, revisions, edit_token }, controller.signal)
        if (!controller.signal.aborted) {
          onSaved(result)
          setSaved(result)
        }
      } else {
        const fragment = await previewRepoRevisions({ repo, version, revisions }, controller.signal)
        if (!controller.signal.aborted) setYAML(fragment)
      }
    } catch (cause) {
      if (controller.signal.aborted) return
      if (cause instanceof RevisionError && [401, 403, 404].includes(cause.status)) {
        onDenied(action === 'save' && cause.status === 403
          ? 'Saving requires administrator access and managed revisions for this repository.'
          : cause.message)
      } else if (action === 'save' && (!(cause instanceof RevisionError) || cause.status >= 500)) {
        setError('The save could not be confirmed. Keep a copy of your draft and reload to check the configuration.')
      } else setError(cause instanceof Error ? cause.message : 'Could not check this draft.')
    } finally {
      if (!controller.signal.aborted) {
        pending.current = null
        setBusy(undefined)
      }
    }
  }

  return (
    <form className={panel} onSubmit={event => { event.preventDefault(); void submit('preview') }}>
      <div className={actions}>
        <h2 className={heading}>Revision draft</h2>
        <span className={css({ ...TYPE.small, marginLeft: 'auto' })}>{rows.length} of {MAX_EXTRA_REVISIONS} additional revisions</span>
      </div>
      <div>
        Choose a selector for each branch or tag, then search with <code>rev:selector</code>.
        {' '}<code>HEAD</code> is always included.{' '}
        {managed ? 'Saving applies these revisions to the running server.' : 'An operator applies changes through the YAML file.'}
      </div>
      {managed && dirty && rows.length === 0 && <div role="status">Saving will remove all additional revisions and keep only <code>HEAD</code>.</div>}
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
                required disabled={saving} spellCheck={false} autoComplete="off" onChange={e => change(id, { selector: e.target.value })} />
            </label>
            <label className={label}>Type
              <select aria-label={`Type ${index + 1}`} className={input} value={tag ? 'tag' : 'branch'} disabled={saving}
                onChange={e => change(id, { ref: (e.target.value === 'tag' ? tagPrefix : branchPrefix) + name })}>
                <option value="branch">Branch</option>
                <option value="tag">Tag</option>
              </select>
            </label>
            <label className={label}>Name
              <input aria-label={`Name ${index + 1}`} className={input} value={name} placeholder={tag ? 'v1.0' : 'release/1'}
                required disabled={saving} spellCheck={false} autoComplete="off" onChange={e => change(id, { ref: prefix + e.target.value })} />
            </label>
            <button type="button" aria-label={`Remove revision ${index + 1}`} className={button} disabled={saving}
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
        <button type="button" className={button} ref={addButton} disabled={saving || rows.length >= MAX_EXTRA_REVISIONS}
          onClick={() => {
            const id = nextID.current++
            focusNew.current = id
            edit([...rows, { selector: '', ref: branchPrefix, id }])
          }}>Add revision</button>
        <button type="button" className={button} disabled={saving} onClick={reload}>Reload draft</button>
        <button type="submit" className={managed ? button : primary} disabled={!!busy || (!rows.length && !config.revisions.length)}>
          {busy === 'preview' ? 'Checking…' : 'Preview YAML'}
        </button>
        {managed && (
          <button type="button" className={primary} disabled={!!busy || !dirty}
            onClick={e => { if (e.currentTarget.form?.reportValidity()) void submit('save') }}>
            {saving ? 'Saving…' : 'Save revisions'}
          </button>
        )}
      </div>
      {error && <ErrorNotice>{error}</ErrorNotice>}
      {saved && <SaveStatus result={saved} />}
      {yaml !== undefined && <Preview yaml={yaml} managed={managed} />}
    </form>
  )
}

function SaveStatus({ result }: { result: SavedRepoRevisions }) {
  const outcome = {
    scheduled: { tone: 'green', message: 'The update entered the queue. Check Indexed for the published revisions.' },
    deferred: { tone: 'amber', message: 'Scheduling was deferred. The server will retry automatically.' },
    unreachable: { tone: 'red', message: 'The update could not be queued. Check the repository connection.' },
    unchanged: { tone: 'neutral', message: 'The revision mappings were already current.' },
  } as const
  const { tone, message } = outcome[result.scheduling]
  return (
    <div role="status">
      <StateNotice tone={result.durability_uncertain && tone !== 'red' ? 'amber' : tone}
        title={result.durability_uncertain ? `Configuration v${result.version} is active.` : `Saved configuration v${result.version}.`}>
        {message}
      </StateNotice>
      {result.durability_uncertain && <ErrorNotice>Disk durability is uncertain. Verify the managed revisions before restarting.</ErrorNotice>}
    </div>
  )
}

function Preview({ yaml, managed }: { yaml: string; managed: boolean }) {
  const { css, tok, heading, actions, button } = useEditorStyles()
  const [state, copy] = useCopy(yaml)
  return (
    <section aria-live="polite" className={css({ display: 'grid', gap: '10px', minWidth: 0, borderTop: `1px solid ${tok.cardBorder}`, paddingTop: '14px' })}>
      {yaml ? <>
        <div className={actions}>
          <h3 className={heading}>YAML preview</h3>
          <button type="button" className={button} onClick={() => void copy(yaml)}>{state === 'done' ? 'Copied' : 'Copy YAML'}</button>
        </div>
        {managed
          ? <div>Use this export to return to YAML ownership. Remove the repository from <code>managed_revisions</code> before adding its entry under <code>revisions:</code> and restarting.</div>
          : <div>Add or replace only this repository’s entry under <code>revisions:</code>. Match the file’s indentation.</div>}
        <pre className={css({ ...TYPE.small, fontFamily: FONTS.MONO, whiteSpace: 'pre-wrap', margin: 0, padding: '12px', backgroundColor: tok.fill, color: tok.textPrimary })}>{yaml}</pre>
        {state === 'failed' && <ErrorNotice>Clipboard unavailable. Select and copy the YAML above.</ErrorNotice>}
      </> : managed ? <div>Only <code>HEAD</code> will remain. There is no YAML entry to export.</div>
        : <div>Remove this repository’s entry under <code>revisions:</code> to keep only <code>HEAD</code>.</div>}
      {!managed && <div>For a reloadable <code>-config</code> file, send <code>SIGHUP</code> and check <a className={css({ color: tok.selectedText })} href="/api/reload-status" target="_blank" rel="noopener noreferrer">reload status</a>.
        {' '}Preview checks the mapping syntax. Indexing checks whether the refs resolve.
      </div>}
    </section>
  )
}
