import { useCopy } from '../useCopy'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useStyletron } from 'baseui'
import { Spinner } from 'baseui/spinner'
import { ErrorNotice } from '../components/kit'
import { fetchRepoStatus, postReindex } from '../api'
import type { RepoStatus } from '../api'
import { usePhebsTokens, FONTS, MOTION, animated, focusRing } from '../theme'
import RevisionEditor from './RevisionEditor'
import { href, navigate } from '../router'
import { SearchIcon, CopyIcon, CheckIcon } from '../icons'
import { isAbortError, relTime, repoFilter } from '../util'

// T5.4/T5.5: repo table over /api/repo-status, polled so job-state
// transitions and the reindex buttons' effects show up within one cycle.
const POLL_MS = 3000

export default function ReposPage({ isAdmin = false, canManageConnections = false, serviceDirectoryAvailable = false, revisionRepo }: {
  isAdmin?: boolean
  canManageConnections?: boolean
  serviceDirectoryAvailable?: boolean
  revisionRepo?: string | null
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const [repos, setRepos] = useState<RepoStatus[] | null>(null)
  const [error, setError] = useState('')
  const [reindexingAll, setReindexingAll] = useState(false)
  const refreshGeneration = useRef(0)
  const refreshController = useRef<AbortController | null>(null)

  const refresh = useCallback(async () => {
    const generation = ++refreshGeneration.current
    refreshController.current?.abort()
    const controller = new AbortController()
    refreshController.current = controller
    try {
      const rows = await fetchRepoStatus(controller.signal)
      if (generation !== refreshGeneration.current) return
      setRepos(rows)
      setError('')
    } catch (caught) {
      if (!isAbortError(caught) && generation === refreshGeneration.current) {
        setError(String(caught))
      }
    }
  }, [])

  useEffect(() => {
    let active = true
    let id: ReturnType<typeof setTimeout>
    const poll = async () => {
      await refresh()
      if (active) id = setTimeout(() => void poll(), POLL_MS)
    }
    void poll()
    return () => {
      active = false
      clearTimeout(id)
      refreshController.current?.abort()
    }
  }, [refresh])

  const reindex = async (name: string) => {
    try {
      await postReindex(name, true)
      await refresh()
    } catch (caught) {
      setError(String(caught))
    }
  }

  const reindexAll = async () => {
    setReindexingAll(true)
    try {
      const outcomes = await Promise.allSettled(
        (repos ?? []).map((repo) => postReindex(repo.name, true)),
      )
      await refresh()
      const failed = outcomes.find((outcome) => outcome.status === 'rejected')
      if (failed?.status === 'rejected') throw failed.reason
    } catch (caught) {
      setError(String(caught))
    } finally {
      setReindexingAll(false)
    }
  }

  // Fail closed with context: a poll error never discards the last-good
  // table. The band names the failure; the POLL_MS cycle self-heals it.
  if (repos === null) {
    if (error) return <ErrorNotice>Repository status poll failed: {error}. Polling continues.</ErrorNotice>
    return <Spinner $size="small" />
  }

  if (isAdmin && revisionRepo) {
    const selected = repos.find(repo => repo.name === revisionRepo)
    return (
      <>
        <a href={href('/repos')} className={css({ color: tok.selectedText, fontSize: '13px', ':focus-visible': focusRing(tok) })}>← Repositories</a>
        {error && <ErrorNotice>Repository status failed to refresh. Indexed revisions show the last successful reading.</ErrorNotice>}
        {selected
          ? <RevisionEditor key={selected.name} repo={selected} />
          : <ErrorNotice onRetry={() => void refresh()}>This repository is unavailable or no longer visible.</ErrorNotice>}
      </>
    )
  }

  const indexed = repos.filter((r) => r.indexed_commit_hash).length
  const running = repos.filter((r) => r.last_index_job && !['done', 'failed', 'canceled'].includes(r.last_index_job.status)).length
  const indexingStateUnavailable = repos.some((r) => r.last_index_job_state === 'unavailable')

  return (
    <>
    {error && (
      <div className={css({ marginBottom: '12px' })}>
        <ErrorNotice>Repository status poll failed: {error}. Showing the last successful reading; polling continues.</ErrorNotice>
      </div>
    )}
    <div className={css({ border: `1px solid ${tok.cardBorder}`, borderRadius: '8px', overflow: 'hidden' })}>
      <div className={css({
        height: '38px', display: 'flex', alignItems: 'center', gap: '10px',
        padding: '0 12px', backgroundColor: tok.bandBg, borderBottom: `1px solid ${tok.cardBorder}`,
        ...(isAdmin && canManageConnections ? { '@media screen and (max-width: 720px)': { height: 'auto', padding: '8px 12px', flexWrap: 'wrap' } } : {}),
      })}>
        <span className={css({ fontSize: '14px', lineHeight: '18px', fontWeight: 600, color: tok.textPrimary })}>
          Repositories
        </span>
        <span className={css({ fontSize: '12px', lineHeight: '16px', color: tok.textTertiary, '@media screen and (max-width: 520px)': { display: 'none' } })}>
          {repos.length} · {indexed} indexed · {indexingStateUnavailable ? 'indexing status unavailable' : `${running} indexing`}
        </span>
        <span className={css({ flex: 1 })} />
        {isAdmin && canManageConnections && (
          <a href={href('/repos/connections')} className={css({ fontSize: '12px', color: tok.selectedText, ':focus-visible': focusRing(tok) })}>
            Manage connections
          </a>
        )}
        {isAdmin && (
          <button
            type="button"
            disabled={reindexingAll}
            onClick={() => void reindexAll()}
            className={css({
              height: '26px',
              display: 'inline-flex',
              alignItems: 'center',
              fontSize: '12.5px',
              lineHeight: '16px',
              color: tok.textSecondary,
              backgroundColor: tok.fill,
              border: 'none',
              borderRadius: '7px',
              padding: '0 10px',
              cursor: reindexingAll ? 'default' : 'pointer',
              opacity: reindexingAll ? 0.6 : 1,
              ':hover': reindexingAll ? {} : { backgroundColor: tok.hoverFill, color: tok.textPrimary },
            })}
          >
            {reindexingAll ? 'Queuing all scopes…' : 'Reindex all scopes'}
          </button>
        )}
      </div>

      {repos.length === 0 ? (
        <div className={css({ color: tok.textTertiary, padding: '28px 12px', fontSize: '13px' })}>
          {isAdmin && canManageConnections ? (
            'No repositories yet. Choose Manage connections to add an approved source or check discovery.'
          ) : isAdmin ? (
            <>
              No repositories yet. Add a connection to the YAML file passed to <code>phebs serve -config</code>.
              {' '}Send <code>SIGHUP</code> to the server, then check <code>/api/reload-status</code> for discovery progress.
              {' '}If your deployment copies configuration at startup, restart it to pick up the change.
            </>
          ) : (
            'No repositories are visible to you. Ask an administrator to check repository access and discovery.'
          )}
        </div>
      ) : (
        <div className={css({ overflowX: 'auto' })}>
          <table className={css({ width: '100%', minWidth: '860px', borderCollapse: 'collapse', fontSize: '13px' })}>
            <thead>
              <tr className={css({ borderBottom: `1px solid ${tok.innerSep}` })}>
                {['Repository', 'Connection', 'Status', 'Last indexed', 'Commit', ''].map((h, i) => (
                  <th
                    key={i}
                    className={css({ textAlign: i === 5 ? 'right' : 'left', fontSize: '11.5px', lineHeight: '14px', fontWeight: 500, color: tok.textTertiary, padding: '8px 12px', whiteSpace: 'nowrap' })}
                  >
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {repos.map((r) => (
                <Row key={r.name} repo={r} canReindex={isAdmin} canBrowseServices={serviceDirectoryAvailable} onReindex={() => void reindex(r.name)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
    </>
  )
}

function Row({ repo, canReindex, canBrowseServices, onReindex }: { repo: RepoStatus; canReindex: boolean; canBrowseServices: boolean; onReindex: () => void }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const job = repo.last_index_job
  const running = !!job && !['done', 'failed', 'canceled'].includes(job.status)
  const reindexDisabled = running || repo.last_index_job_state === 'unavailable'
  const replacementScope = repo.analysis_unit?.search_index_posture === 'focused'
    ? `${repo.analysis_unit.name} unit`
    : 'whole repository'
  const reindexVerb = job?.status === 'failed' ? 'Retry' : 'Reindex'
  const cell = css({ height: '40px', padding: '0 12px', verticalAlign: 'middle', whiteSpace: 'nowrap' })
  return (
    <tr className={css({ height: '40px', borderBottom: `1px solid ${tok.innerSep}`, ':last-child': { borderBottom: 'none' }, ':hover': { backgroundColor: tok.hoverFill } })}>
      <td className={cell}>
        <div className={css({ display: 'flex', alignItems: 'center', gap: '8px' })}>
          <span className={css({ fontWeight: 500, color: tok.textPrimary })}>{repo.name}</span>
          {canReindex && (
            <a href={href('/repos', { revisions: repo.name })} aria-label={`Edit revisions for ${repo.name}`}
              className={css({ fontSize: '12px', color: tok.selectedText, textUnderlineOffset: '3px', ':focus-visible': focusRing(tok) })}>
              Edit revisions
            </a>
          )}
          {repo.orphaned && <Pill text="orphaned" bg={tok.deletedLineBg} fg={tok.status.conflict.text} />}
          {(repo.indexed_revisions?.length ?? 0) > 1 && (
            <Pill text={`${repo.indexed_revisions?.length} revs`} bg={tok.fill} fg={tok.textSecondary} />
          )}
        </div>
      </td>
      <td className={cell}>
        <div className={css({ display: 'flex', alignItems: 'center', gap: '4px', flexWrap: 'nowrap' })}>
          {(repo.connections ?? []).map((c) => (
            <Pill key={c} text={c} bg={tok.fill} fg={tok.textSecondary} />
          ))}
          {(repo.connections ?? []).length === 0 && <span className={css({ color: tok.textTertiary })}>—</span>}
        </div>
      </td>
      <td className={cell}>
        <Status job={job} state={repo.last_index_job_state} />
      </td>
      <td className={cell}>
        {repo.indexed_at ? (
          <span className={css({ color: tok.textSecondary })} title={new Date(repo.indexed_at).toLocaleString()}>
            {relTime(repo.indexed_at)}
          </span>
        ) : (
          <span className={css({ color: tok.textTertiary })}>—</span>
        )}
      </td>
      <td className={cell}>
        {repo.indexed_commit_hash ? <CommitChip hash={repo.indexed_commit_hash} /> : <span className={css({ color: tok.textTertiary })}>—</span>}
      </td>
      <td className={cell}>
        <div className={css({ display: 'flex', gap: '4px', justifyContent: 'flex-end' })}>
          {canBrowseServices && (
            <a
              href={href('/services', { repository: repo.name })}
              title="Open service directory"
              className={css({ height: '26px', display: 'inline-flex', alignItems: 'center', padding: '0 9px', borderRadius: '7px', backgroundColor: tok.fill, color: tok.textSecondary, textDecoration: 'none', fontSize: '12px', lineHeight: '16px', ':hover': { backgroundColor: tok.hoverFill, color: tok.textPrimary }, ':focus-visible': { outline: `2px solid ${tok.accent}`, outlineOffset: '1px' } })}
            >
              Services
            </a>
          )}
          <button
            type="button"
            title="Search in this repo"
            onClick={() => navigate('/search', { q: `${repoFilter(repo.name)} ` })}
            className={css(iconBtn(tok))}
          >
            <SearchIcon size={13} />
          </button>
          {canReindex && (
            <button
              type="button"
              disabled={reindexDisabled}
              title={repo.last_index_job_state === 'unavailable'
                ? `Index job status unavailable for ${replacementScope}`
                : `${reindexVerb} ${replacementScope}`}
              aria-label={`${reindexVerb} ${replacementScope}`}
              onClick={onReindex}
              className={css({
                height: '26px',
                display: 'inline-flex',
                alignItems: 'center',
                fontSize: '12.5px',
                lineHeight: '16px',
                color: reindexDisabled ? tok.textTertiary : tok.textSecondary,
                backgroundColor: tok.fill,
                border: 'none',
                borderRadius: '7px',
                padding: '0 10px',
                cursor: reindexDisabled ? 'default' : 'pointer',
                opacity: reindexDisabled ? 0.6 : 1,
                ':hover': reindexDisabled ? {} : { backgroundColor: tok.hoverFill, color: tok.textPrimary },
              })}
            >
              {reindexVerb} {replacementScope}
            </button>
          )}
        </div>
      </td>
    </tr>
  )
}

function Status({ job, state }: { job: RepoStatus['last_index_job']; state: RepoStatus['last_index_job_state'] }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  if (!job && state === 'unavailable') {
    return <span className={css({ display: 'flex', alignItems: 'center', gap: '6px', color: tok.textTertiary })}><Dot color={tok.status.unavailable.solid} /> status unavailable</span>
  }
  if (!job) return <span className={css({ display: 'flex', alignItems: 'center', gap: '6px', color: tok.textTertiary })}><Dot color={tok.gutter} /> never indexed</span>
  const map: Record<string, { color: string; label: string }> = {
    done: { color: tok.status.current.solid, label: 'Indexed' },
    failed: { color: tok.status.conflict.solid, label: 'Failed' },
    canceled: { color: tok.gutter, label: 'Canceled' },
  }
  const running = !['done', 'failed', 'canceled'].includes(job.status)
  const s = map[job.status] ?? { color: tok.status.unavailable.solid, label: 'Indexing…' }
  return (
    <span className={css({ display: 'flex', alignItems: 'center', gap: '6px', minWidth: 0, color: tok.textSecondary })}>
      <Dot color={s.color} pulse={running} />
      <span className={css({ flexShrink: 0 })}>{s.label}</span>
      {job.status === 'failed' && job.error && (
        <span className={css({ minWidth: 0, maxWidth: '220px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontFamily: FONTS.MONO, fontSize: '11px', color: tok.status.conflict.text })} title={job.error}>
          {job.error}
        </span>
      )}
    </span>
  )
}

function Dot({ color, pulse }: { color: string; pulse?: boolean }) {
  const [css] = useStyletron()
  return (
    <span
      className={css({
        width: '7px',
        height: '7px',
        borderRadius: '50%',
        backgroundColor: color,
        flexShrink: 0,
        ...(pulse
          ? animated({ '0%,100%': { opacity: 1 }, '50%': { opacity: 0.35 } }, { duration: MOTION.pulse, easing: MOTION.ease, loop: true })
          : {}),
      })}
    />
  )
}

function Pill({ text, bg, fg }: { text: string; bg: string; fg: string }) {
  const [css] = useStyletron()
  return (
    <span className={css({ fontSize: '12px', backgroundColor: bg, color: fg, borderRadius: '999px', padding: '2px 8px', whiteSpace: 'nowrap' })}>{text}</span>
  )
}

function CommitChip({ hash }: { hash: string }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const [state, copy] = useCopy(hash)
  const done = state === 'done'
  return (
    <button
      type="button"
      title={state === 'done' ? 'Commit copied' : state === 'failed' ? 'Copy failed — select the commit to copy manually' : 'Copy commit'}
      aria-label={state === 'done' ? 'Commit copied' : state === 'failed' ? 'Copy commit failed' : 'Copy commit'}
      onClick={() => void copy(hash)}
      className={css({ display: 'inline-flex', alignItems: 'center', gap: '5px', fontFamily: FONTS.MONO, fontSize: '11.5px', lineHeight: '15px', color: tok.textSecondary, backgroundColor: tok.hoverFill, border: `1px solid ${tok.cardBorder}`, borderRadius: '5px', padding: '2px 7px', cursor: 'pointer', ':hover': { color: tok.textPrimary } })}
    >
      {state === 'failed' ? hash : hash.slice(0, 7)}
      <span className={css({ display: 'flex', color: done ? tok.status.current.solid : state === 'failed' ? tok.status.conflict.text : tok.textTertiary })}>{done ? <CheckIcon size={12} /> : <CopyIcon size={12} />}</span>
    </button>
  )
}

function iconBtn(tok: ReturnType<typeof usePhebsTokens>) {
  return { display: 'flex', alignItems: 'center', justifyContent: 'center', width: '28px', height: '28px', color: tok.textTertiary, backgroundColor: 'transparent', border: 'none', borderRadius: '7px', cursor: 'pointer', ':hover': { backgroundColor: tok.hoverFill, color: tok.textPrimary } }
}
