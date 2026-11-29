import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useStyletron } from 'baseui'
import { Button } from 'baseui/button'
import { Input } from 'baseui/input'
import { Notification, KIND as NOTIFICATION_KIND } from 'baseui/notification'
import { Spinner } from 'baseui/spinner'
import { Textarea } from 'baseui/textarea'
import {
  fetchFieldImpact,
  fetchOperationImpact,
  fetchSavedImpact,
  postChangeImpact,
  type CompatibilityFile,
  type ContractImpactReport,
  type ImpactCoverageRow,
  type ImpactEvidenceRow,
} from '../api'
import { ImpactIcon, OpenIcon } from '../icons'
import { SectionHelp } from '../components/SectionHelp'
import { ClaimBoundary, ErrorNotice } from '../components/kit'
import { AnalysisScopePanel } from '../components/AnalysisScopePanel'
import { measuredCount } from '../coverageRun'
import { type GlossaryTermId } from '../glossary.generated'
import { FONTS, TYPE, usePhebsTokens } from '../theme'
import { href, navigate } from '../router'
import { isAbortError } from '../util'
import CallerMapPage from './CallerMapPage'

type Mode = 'operation' | 'field' | 'change'
type FieldProtocol = 'protobuf' | 'thrift'

const qualification = 'Build a bounded, evidence-backed report of resolved evidence, matching calls, and extractor abstentions for an operation, field, or contract change.'
const protobufMaxFieldNumber = 536_870_911
const thriftMaxFieldNumber = 32_767
const supportedCoverageSchemas = new Set([
  'coverage-certificate-v1',
  'coverage-certificate-v2',
  'coverage-certificate-v3',
])
// PHEBS-45: each protocol is served under its own claim; the server refuses
// one whose claim is not released.
const operationImpactProtocols = new Set(['protobuf', 'thrift'])
const operationRouteKeys = new Set(['shape', 'protocol', 'repository', 'lineage', 'operation', 'unit', 'owner', 'path_prefix', 'code_role', 'tier', 'freshness', 'resolution', 'ordering', 'page_size', 'cursor', 'view'])

export default function ImpactPage({
  params,
  compatibilityAvailable,
  capabilities,
}: {
  params: URLSearchParams
  compatibilityAvailable: boolean
  capabilities: readonly string[]
}) {
  const stable = capabilities.includes('contract-impact-operation')
  const legacy = capabilities.includes('contract-impact-report')
  // PHEBS-41: the released change-impact claim serves field and change
  // reports only; its operation questions stay on the exact operation report.
  const change = capabilities.includes('contract-impact-change')
  if (params.has('shape') || (stable && !legacy && !change)) {
    return <OperationImpactView params={params} available={stable} />
  }
  return <LegacyImpactPage params={params} compatibilityAvailable={compatibilityAvailable} capabilities={capabilities} operationAvailable={legacy} />
}

function OperationImpactView({ params, available }: { params: URLSearchParams; available: boolean }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const shape = params.get('shape') ?? 'operation_callers'
  const mixed = [...params.keys()].some((key) => !operationRouteKeys.has(key) || params.getAll(key).length !== 1)
  const pageSize = Number(params.get('page_size') ?? 100)
  if (!available || shape !== 'operation_callers' || mixed || (params.has('protocol') && !operationImpactProtocols.has(params.get('protocol') ?? '')) || !Number.isSafeInteger(pageSize) || pageSize < 0 || pageSize > 100) {
    return <section className={css({ maxWidth: '920px', margin: '0 auto', color: tok.textPrimary })}>
      <h1 className={css({ fontSize: '22px', lineHeight: '30px' })}>Operation impact</h1>
      <Notification kind={NOTIFICATION_KIND.info} overrides={{ Body: { style: { width: 'auto', margin: 0 } } }}>
        {!available ? 'Operation impact is unavailable on this server.' : 'This report supports one exact protobuf or Thrift operation. Field, change, implementation, WIRE, matching-call and saved-report sections are unavailable.'}
      </Notification>
      <a href="#/contracts" className={css({ display: 'inline-flex', marginTop: '16px', color: tok.accent, fontSize: '13px' })}>Select an operation in Contracts</a>
    </section>
  }
  return <CallerMapPage params={params} operationImpact />
}

function LegacyImpactPage({ params, compatibilityAvailable, capabilities, operationAvailable }: {
  params: URLSearchParams
  compatibilityAvailable: boolean
  capabilities: readonly string[]
  operationAvailable: boolean
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const [mode, setMode] = useState<Mode>(operationAvailable ? 'operation' : 'field')
  const [operation, setOperation] = useState(params.get('operation') ?? '')
  const [lineage, setLineage] = useState('')
  const [message, setMessage] = useState('')
  const [fieldNumber, setFieldNumber] = useState('')
  const [fieldProtocol, setFieldProtocol] = useState<FieldProtocol>('protobuf')
  const [before, setBefore] = useState('[]')
  const [after, setAfter] = useState('[]')
  const [reportState, setReport] = useState<{ key: string; value: ContractImpactReport } | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<{ message: string; saved: boolean } | null>(null)
  const requestGeneration = useRef(0)
  const activeRequest = useRef<AbortController | null>(null)
  const savedID = params.get('bundle') ?? ''
  const linkedOperation = params.get('operation') ?? ''
  const requestKey = JSON.stringify([savedID, linkedOperation])
  const report = reportState?.key === requestKey ? reportState.value : null
  const [attempt, setAttempt] = useState(0)

  const cancelRequest = useCallback(() => {
    activeRequest.current?.abort()
    requestGeneration.current++
  }, [])

  useEffect(() => setOperation(linkedOperation), [linkedOperation])

  useEffect(() => {
    activeRequest.current?.abort()
    const generation = ++requestGeneration.current
    setReport(null)
    setLoading(Boolean(savedID))
    setError(null)
    if (!savedID) return cancelRequest
    const controller = new AbortController()
    activeRequest.current = controller
    fetchSavedImpact(savedID, controller.signal)
      .then((result) => {
        if (generation !== requestGeneration.current) return
        if (result.bundle_id !== savedID) throw new Error('The answer names a different saved report than the one requested.')
        setReport({ key: requestKey, value: result })
      })
      .catch((cause) => {
        if (generation === requestGeneration.current && !isAbortError(cause)) setError({ message: String(cause), saved: true })
      })
      .finally(() => {
        if (generation === requestGeneration.current) {
          activeRequest.current = null
          setLoading(false)
        }
      })
    return cancelRequest
  }, [savedID, requestKey, attempt, cancelRequest])

  const selectMode = (next: Mode) => {
    setMode(next)
    setError(null)
  }

  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    activeRequest.current?.abort()
    const generation = ++requestGeneration.current
    const controller = new AbortController()
    activeRequest.current = controller
    setLoading(true)
    setReport(null)
    setError(null)
    try {
      let result: ContractImpactReport
      if (mode === 'operation') {
        if (!operationAvailable) throw new Error('Operation reports are served by the operation impact view.')
        if (!operation.trim()) throw new Error('Enter a canonical /package.Service/Method operation.')
        result = await fetchOperationImpact(operation.trim(), controller.signal)
      } else if (mode === 'field') {
        const number = Number(fieldNumber)
        if (!lineage.trim() || !message.trim()) throw new Error('Enter a lineage and message.')
        const fieldError = validateFieldNumber(fieldProtocol, fieldNumber, number)
        if (fieldError) throw new Error(fieldError)
        result = await fetchFieldImpact(lineage.trim(), message.trim(), number, controller.signal)
      } else {
        if (!compatibilityAvailable) throw new Error('Contract compatibility is unavailable on this server.')
        if (!lineage.trim()) throw new Error('Enter the canonical contract lineage.')
        result = await postChangeImpact({
          lineage: lineage.trim(),
          before: parseFiles(before, 'Before'),
          after: parseFiles(after, 'After'),
        }, controller.signal)
      }
      if (generation !== requestGeneration.current) return
      setReport({ key: requestKey, value: result })
      navigate('/impact', { bundle: result.bundle_id })
    } catch (cause) {
      if (generation === requestGeneration.current && !isAbortError(cause)) {
        setError({ message: cause instanceof Error ? cause.message : String(cause), saved: false })
      }
    } finally {
      if (generation === requestGeneration.current) {
        activeRequest.current = null
        setLoading(false)
      }
    }
  }

  return (
    <div className={css({ maxWidth: '1040px', margin: '0 auto' })}>
      <div className={css({ display: 'flex', alignItems: 'center', gap: '10px', color: tok.textPrimary })}>
        <ImpactIcon size={20} />
        <h1 className={css({ margin: 0, fontSize: '22px', lineHeight: '30px', fontWeight: 650 })}>Contract impact</h1>
      </div>
      <p className={css({ margin: '6px 0 20px', fontSize: '13px', lineHeight: '20px', color: tok.textTertiary })}>
        {qualification}
      </p>

      <form onSubmit={submit} className={css({ border: `1px solid ${tok.cardBorder}`, marginBottom: '16px' })}>
        <div role="tablist" aria-label="Impact report kind" className={css({ display: 'flex', borderBottom: `1px solid ${tok.cardBorder}`, overflowX: 'auto' })}>
          {operationAvailable && <ModeTab selected={mode === 'operation'} onClick={() => selectMode('operation')}>Operation</ModeTab>}
          <ModeTab selected={mode === 'field'} onClick={() => selectMode('field')}>Field</ModeTab>
          {compatibilityAvailable && <ModeTab selected={mode === 'change'} onClick={() => selectMode('change')}>Contract change</ModeTab>}
        </div>
        <div className={css({ padding: '14px', display: 'grid', gap: '12px' })}>
          {mode === 'operation' && operationAvailable && (
            <div className={css({ display: 'flex', gap: '10px', '@media screen and (max-width: 620px)': { flexDirection: 'column' } })}>
              <div className={css({ flex: 1 })}>
                <Input
                  value={operation}
                  onChange={(event) => setOperation(event.currentTarget.value)}
                  aria-label="Canonical operation"
                  placeholder="/package.Service/Method"
                  overrides={{ Input: { style: { fontFamily: FONTS.MONO, fontSize: '13px' } } }}
                />
              </div>
              <Button type="submit" isLoading={loading}>Build report</Button>
            </div>
          )}
          {mode === 'field' && (
            <>
              <div className={css({ display: 'grid', gridTemplateColumns: '130px minmax(0, 1fr) minmax(0, 1fr) 150px', gap: '10px', '@media screen and (max-width: 820px)': { gridTemplateColumns: '1fr' } })}>
                <label className={css({ display: 'grid', gap: '5px', color: tok.textSecondary, fontSize: '11px', fontWeight: 650 })}>
                  Field protocol
                  <select
                    aria-label="Field protocol"
                    value={fieldProtocol}
                    onChange={(event) => setFieldProtocol(event.currentTarget.value as FieldProtocol)}
                    className={css({
                      height: '48px',
                      boxSizing: 'border-box',
                      padding: '0 28px 0 12px',
                      border: `1px solid ${tok.cardBorder}`,
                      borderRadius: 0,
                      backgroundColor: tok.pageBg,
                      color: tok.textPrimary,
                      fontSize: '13px',
                      cursor: 'pointer',
                      ':focus-visible': { outline: `2px solid ${tok.accent}`, outlineOffset: '1px' },
                    })}
                  >
                    <option value="protobuf">Protobuf</option>
                    <option value="thrift">Thrift</option>
                  </select>
                </label>
                <Input value={lineage} onChange={(event) => setLineage(event.currentTarget.value)} aria-label="Contract lineage" placeholder="Contract lineage" />
                <Input value={message} onChange={(event) => setMessage(event.currentTarget.value)} aria-label="Message full name" placeholder="package.Message" />
                <Input
                  value={fieldNumber}
                  onChange={(event) => setFieldNumber(event.currentTarget.value)}
                  aria-label="Field number"
                  placeholder="Field number"
                  type="number"
                  step={1}
                />
              </div>
              <div className={css({ display: 'flex', alignItems: 'center', gap: '12px', flexWrap: 'wrap' })}>
                <Button type="submit" isLoading={loading}>Build report</Button>
                <span className={css({ color: tok.textTertiary, fontSize: '12px', lineHeight: '18px' })}>
                  Protocol validates the field-number range. The report remains neutral and may include every admitted field-reference domain.
                </span>
              </div>
            </>
          )}
          {mode === 'change' && compatibilityAvailable && (
            <>
              <Input value={lineage} onChange={(event) => setLineage(event.currentTarget.value)} aria-label="Contract lineage" placeholder="Canonical contract lineage" />
              <div className={css({ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '10px', '@media screen and (max-width: 720px)': { gridTemplateColumns: '1fr' } })}>
                <FileInput label="Before files (JSON)" value={before} onChange={setBefore} />
                <FileInput label="After files (JSON)" value={after} onChange={setAfter} />
              </div>
              <div className={css({ display: 'flex', alignItems: 'center', gap: '12px', flexWrap: 'wrap' })}>
                <Button type="submit" isLoading={loading}>Build report</Button>
                <span className={css({ color: tok.textTertiary, fontSize: '12px' })}>Each value is a JSON array of {'{"path":"...proto","content":"..."}'} objects.</span>
              </div>
            </>
          )}
        </div>
      </form>

      {error && (
        <ErrorNotice onRetry={error.saved ? () => setAttempt((value) => value + 1) : undefined}>
          {error.message}
        </ErrorNotice>
      )}
      {loading && !report && <Spinner $size="small" />}
      {report && <ReportView report={report} capabilities={capabilities} />}
    </div>
  )
}

function validateFieldNumber(protocol: FieldProtocol, raw: string, number: number) {
  if (raw.trim() === '' || !Number.isInteger(number)) {
    return 'Enter a whole field number.'
  }
  if (protocol === 'thrift') {
    return number < 0 || number > thriftMaxFieldNumber
      ? `Thrift field numbers must be between 0 and ${thriftMaxFieldNumber}.`
      : ''
  }
  if (number < 1 || number > protobufMaxFieldNumber) {
    return `Protobuf field numbers must be between 1 and ${protobufMaxFieldNumber}.`
  }
  if (number >= 19_000 && number <= 19_999) {
    return 'Protobuf field numbers 19000 through 19999 are reserved.'
  }
  return ''
}

function parseFiles(value: string, label: string): CompatibilityFile[] {
  let parsed: unknown
  try {
    parsed = JSON.parse(value)
  } catch {
    throw new Error(`${label} files must be valid JSON.`)
  }
  if (!Array.isArray(parsed) || parsed.length === 0 || parsed.some((file) =>
    typeof file !== 'object' || file === null ||
    typeof (file as Record<string, unknown>).path !== 'string' ||
    typeof (file as Record<string, unknown>).content !== 'string')) {
    throw new Error(`${label} files must be a non-empty array of path/content objects.`)
  }
  return parsed as CompatibilityFile[]
}

function ModeTab({ selected, onClick, children }: { selected: boolean; onClick: () => void; children: React.ReactNode }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return (
    <button
      type="button"
      role="tab"
      aria-selected={selected}
      onClick={onClick}
      className={css({
        minHeight: '42px', padding: '0 16px', border: 'none', borderBottom: selected ? `2px solid ${tok.accent}` : '2px solid transparent',
        backgroundColor: 'transparent', color: selected ? tok.accent : tok.textSecondary, fontSize: '13px', fontWeight: selected ? 600 : 450,
        cursor: 'pointer', whiteSpace: 'nowrap', ':hover': { color: tok.textPrimary, backgroundColor: tok.hoverFill },
        ':focus-visible': { outline: `2px solid ${tok.accent}`, outlineOffset: '-2px' },
      })}
    >
      {children}
    </button>
  )
}

function FileInput({ label, value, onChange }: { label: string; value: string; onChange: (value: string) => void }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return (
    <label className={css({ display: 'grid', gap: '6px', color: tok.textSecondary, fontSize: '12px', fontWeight: 500 })}>
      {label}
      <Textarea
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        aria-label={label}
        overrides={{ Input: { style: { minHeight: '150px', fontFamily: FONTS.MONO, fontSize: '12px', lineHeight: '18px' } } }}
      />
    </label>
  )
}

function ReportView({
  report,
  capabilities,
}: {
  report: ContractImpactReport
  capabilities: readonly string[]
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const enabledCapabilities = useMemo(() => {
    const enabled = new Set(capabilities)
    if (supportedCoverageSchemas.has(report.coverage.schema_version)) {
      enabled.add('coverage-certificate')
    }
    return enabled
  }, [capabilities, report.coverage.schema_version])
  const conclusionTone = report.compatibility
    ? report.compatibility.compatible ? tok.status.current : tok.status.conflict
    : { text: tok.accent, solid: tok.accent }
  return (
    <div data-testid="impact-report">
      <section className={css({ border: `1px solid ${conclusionTone.solid}`, padding: '12px 14px', marginBottom: '20px' })}>
        <div className={css({ color: conclusionTone.text, fontSize: '14px', fontWeight: 600, lineHeight: '20px' })}>{report.conclusion.text}</div>
        <div className={css({ display: 'flex', flexWrap: 'wrap', gap: '4px 16px', minWidth: 0, marginTop: '5px', fontSize: '11px', lineHeight: '17px', color: tok.textTertiary, fontFamily: FONTS.MONO })}>
          <span className={css({ minWidth: 0, overflowWrap: 'anywhere' })}>bundle {report.bundle_id}</span>
          <span className={css({ minWidth: 0, overflowWrap: 'anywhere' })}>coverage {report.conclusion.coverage_digest}</span>
        </div>
      </section>

      <CoverageSection report={report} enabledCapabilities={enabledCapabilities} />
      {report.compatibility && <CompatibilitySection report={report} />}
      <EvidenceSection
        title="Resolved evidence"
        rows={report.resolved_evidence}
        empty="No declaration-resolved or field-reference evidence was found within the stated evidence scope; this does not establish absence."
        enabledCapabilities={enabledCapabilities}
      />
      <EvidenceSection
        title="Matching call evidence"
        termId="matching_static_evidence"
        rows={report.matching_call_evidence}
        empty="No operation-name call evidence was found within the stated evidence scope; this does not establish absence."
        enabledCapabilities={enabledCapabilities}
      />
      <EvidenceSection
        title="Extractor abstentions"
        termId="could_not_resolve"
        rows={report.extractor_abstentions}
        empty="No extractor abstention evidence was recorded within the stated evidence scope."
        enabledCapabilities={enabledCapabilities}
        unresolved
      />
      <div className={css({ marginTop: '20px' })}>
        <ClaimBoundary caveat={report.caveat} />
      </div>
    </div>
  )
}

function CompatibilitySection({ report }: { report: ContractImpactReport }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const result = report.compatibility
  if (!result) return null
  return (
    <section className={css({ marginBottom: '22px' })}>
      <SectionHeading>Compatibility classification</SectionHeading>
      <div className={css({ fontSize: '13px', color: result.compatible ? tok.status.current.text : tok.status.conflict.text, marginBottom: '8px' })}>
        Buf {result.extraction_run.policy}: {result.compatible ? 'compatible for the committed inputs' : 'breaking findings for the committed inputs'}
      </div>
      {result.violations.length > 0 && (
        <div className={css({ overflowX: 'auto' })}>
          <table className={css(tableStyle())}>
            <thead><tr>{['Input span', 'Rule', 'Finding', 'Affected field'].map((heading) => <HeaderCell key={heading}>{heading}</HeaderCell>)}</tr></thead>
            <tbody>
              {result.violations.map((violation, index) => (
                <tr key={`${violation.path}:${violation.start_line}:${violation.rule}:${index}`} className={css({ borderBottom: `1px solid ${tok.innerSep}` })}>
                  <Cell mono>{violation.snapshot}/{violation.path}:{violation.start_line}</Cell>
                  <Cell mono>{violation.rule}</Cell>
                  <Cell>{violation.message}</Cell>
                  <Cell mono>{violation.affected_field ? `${violation.affected_field.message}#${violation.affected_field.field_number}` : '—'}</Cell>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

function EvidenceSection({
  title,
  termId,
  rows,
  empty,
  enabledCapabilities,
  unresolved = false,
}: {
  title: string
  termId?: GlossaryTermId
  rows: ImpactEvidenceRow[]
  empty: string
  enabledCapabilities: ReadonlySet<string>
  unresolved?: boolean
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return (
    <section className={css({ marginBottom: '22px' })}>
      <SectionHeading termId={termId} enabledCapabilities={enabledCapabilities}>{title}</SectionHeading>
      {rows.length === 0 ? (
        <div className={css({ fontSize: '13px', lineHeight: '20px', color: tok.textTertiary, padding: '4px 0' })}>{empty}</div>
      ) : (
        <div className={css({ overflowX: 'auto' })}>
          <table className={css(tableStyle())}>
            <thead><tr>{['Pinned evidence', 'Protocol / domain', unresolved ? 'Reason unresolved' : 'Classification', 'Tier', 'Code role', 'Freshness'].map((heading) => <HeaderCell key={heading}>{heading}</HeaderCell>)}</tr></thead>
            <tbody>
              {rows.map((row) => <EvidenceRow key={`${row.domain}:${row.assertion_id}:${row.evidence_atom_id}:${row.repository}:${row.path}:${row.start_line}`} row={row} unresolved={unresolved} />)}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

function EvidenceRow({ row, unresolved }: { row: ImpactEvidenceRow; unresolved: boolean }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const sourceHref = href('/file', { repo: row.repository, path: row.path, ref: row.commit, L: String(row.start_line) })
  return (
    <tr className={css({ borderBottom: `1px solid ${tok.innerSep}`, ':hover': { backgroundColor: tok.hoverFill } })}>
      <Cell>
        <a href={sourceHref} className={css({ display: 'inline-flex', alignItems: 'center', gap: '5px', color: tok.accent, textDecoration: 'none', ':hover': { textDecoration: 'underline' } })}>
          <span>{row.repository}/{row.path}:{row.start_line}{row.end_line !== row.start_line ? `–${row.end_line}` : ''}</span>
          <OpenIcon size={13} />
        </a>
        <div data-evidence-metadata="impact-evidence-byte-qualifier" className={css({ marginTop: '3px', fontFamily: FONTS.MONO, fontSize: TYPE.evidenceMetadata.fontSize, color: tok.textTertiary })}>
          {shortCommit(row.commit)} · bytes {row.start_byte}–{row.end_byte} · {row.evidence_atom_id}
        </div>
      </Cell>
      <Cell>
        <div>{row.protocol || 'unknown'}</div>
        <div className={css({ marginTop: '2px', color: tok.textTertiary, fontFamily: FONTS.MONO, fontSize: '11px' })}>
          {row.domain}
        </div>
      </Cell>
      <Cell>{unresolved ? row.reason || row.classification : [row.classification, row.reason].filter(Boolean).join(' · ')}</Cell>
      <Cell mono>{row.tier}</Cell>
      <Cell>{row.code_role || '—'}</Cell>
      <Cell><span className={css({ color: row.fresh ? tok.status.current.text : tok.status.stale.text })}>{row.fresh ? 'current' : 'stale'}</span></Cell>
    </tr>
  )
}

function CoverageSection({
  report,
  enabledCapabilities,
}: {
  report: ContractImpactReport
  enabledCapabilities: ReadonlySet<string>
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const stateCounts = new Map<string, number>()
  for (const row of report.coverage_rows) {
    stateCounts.set(row.state, (stateCounts.get(row.state) ?? 0) + 1)
  }
  const stateSummary = [...stateCounts.entries()]
    .map(([state, count]) => `${count} ${stateLabel(state)}`)
    .join(' · ')
  return (
    <section>
      <AnalysisScopePanel
        id="impact-analysis-scope"
        certificate={report.coverage}
        enabledCapabilities={enabledCapabilities}
        gaps={report.coverage_rows
          .filter((row) => row.state !== 'covered')
          .map((row) => ({
            repository: row.repository,
            domain: row.domain,
            state: row.state,
            reason: row.reason || row.failures?.join('; '),
          }))}
      />
      <div className={css({
        marginBottom: '12px',
        color: tok.textSecondary,
        fontSize: '13px',
        lineHeight: '20px',
      })}>
        These states qualify the adjacent evidence. They are not an accuracy,
        completeness, runtime-use, or safe-to-change score.
      </div>
      <details
        className={css({
          border: `1px solid ${tok.cardBorder}`,
          color: tok.textTertiary,
          fontSize: '12px',
        })}
      >
        <summary className={css({
          minHeight: '40px',
          boxSizing: 'border-box',
          padding: '8px 10px',
          display: 'flex',
          alignItems: 'center',
          gap: '8px',
          cursor: 'pointer',
          color: tok.textSecondary,
          ':hover': { color: tok.textPrimary, backgroundColor: tok.hoverFill },
          ':focus-visible': { outline: `2px solid ${tok.accent}`, outlineOffset: '2px' },
        })}>
          <span className={css({ fontWeight: 650 })}>Domain coverage rows</span>
          <span className={css({ color: tok.textTertiary })}>{stateSummary}</span>
          <span className={css({
            minWidth: 0,
            marginLeft: 'auto',
            overflowWrap: 'anywhere',
            textAlign: 'right',
            fontFamily: FONTS.MONO,
            fontSize: '11px',
            color: tok.textTertiary,
            '@media screen and (max-width: 620px)': {
              display: 'none',
            },
          })}>
            {report.coverage.digest}
          </span>
        </summary>
        <div className={css({ padding: '10px', borderTop: `1px solid ${tok.cardBorder}` })}>
          <div className={css({ overflowX: 'auto' })}>
            <table className={css(tableStyle())}>
              <thead><tr>{['Repository / domain', 'State', 'Indexed / evidence revision', 'Assertions', 'Unresolved', 'Failure / unsupported reason'].map((heading) => <HeaderCell key={heading}>{heading}</HeaderCell>)}</tr></thead>
              <tbody>{report.coverage_rows.map((row) => <CoverageRow key={`${row.repository}:${row.domain}`} row={row} />)}</tbody>
            </table>
          </div>
          <details className={css({ marginTop: '10px' })}>
            <summary className={css({ cursor: 'pointer', ':hover': { color: tok.textPrimary } })}>Canonical certificate JSON</summary>
            <pre className={css({ margin: '8px 0 0', padding: '12px', overflowX: 'auto', backgroundColor: tok.bandBg, color: tok.textSecondary, fontFamily: FONTS.MONO, fontSize: '11px', lineHeight: '17px', border: `1px solid ${tok.cardBorder}` })}>
              {JSON.stringify(report.coverage, null, 2)}
            </pre>
          </details>
        </div>
      </details>
    </section>
  )
}

function CoverageRow({ row }: { row: ImpactCoverageRow }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  const stateColor = row.state === 'covered' ? tok.status.current.text
    : row.state === 'stale' || row.state === 'processing' || row.state === 'covered_with_failed_replacement' ? tok.status.stale.text
      : tok.status.conflict.text
  return (
    <tr className={css({ borderBottom: `1px solid ${tok.innerSep}` })}>
      <Cell><div>{row.repository}</div><div className={css({ color: tok.textTertiary, marginTop: '2px' })}>{row.domain}</div></Cell>
      <Cell><span className={css({ color: stateColor })}>{stateLabel(row.state)}</span></Cell>
      <Cell mono>{shortCommit(row.indexed_commit)} / {shortCommit(row.evidence_commit)}</Cell>
      <Cell mono>{measuredCount(row.assertion_count, row.count_posture)}</Cell>
      <Cell mono>{measuredCount(row.unresolved_count, row.count_posture)}</Cell>
      <Cell>{row.reason || row.failures?.join('; ') || '—'}</Cell>
    </tr>
  )
}

function SectionHeading({
  children,
  termId,
  enabledCapabilities,
}: {
  children?: React.ReactNode
  termId?: GlossaryTermId
  enabledCapabilities?: ReadonlySet<string>
}) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return (
    <div className={css({
      minHeight: '22px',
      margin: '0 0 10px',
      display: 'flex',
      alignItems: 'center',
      gap: '7px',
    })}>
      <h2 className={css({
        margin: 0,
        color: tok.textPrimary,
        fontSize: '15px',
        lineHeight: '22px',
        fontWeight: 650,
      })}>
        {children}
      </h2>
      {termId && enabledCapabilities ? (
        <SectionHelp termId={termId} enabledCapabilities={enabledCapabilities} />
      ) : null}
    </div>
  )
}

function HeaderCell({ children }: { children: React.ReactNode }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return <th className={css({ textAlign: 'left', padding: '0 14px 8px 0', color: tok.textTertiary, fontFamily: FONTS.MONO, fontSize: '11px', lineHeight: '15px', fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.03em', whiteSpace: 'nowrap', borderBottom: `1px solid ${tok.cardBorder}` })}>{children}</th>
}

function Cell({ children, mono = false }: { children: React.ReactNode; mono?: boolean }) {
  const [css] = useStyletron()
  const tok = usePhebsTokens()
  return <td className={css({ padding: '10px 14px 10px 0', color: tok.textSecondary, fontFamily: mono ? FONTS.MONO : undefined, fontSize: mono ? '11px' : '12px', lineHeight: '18px', verticalAlign: 'top' })}>{children}</td>
}

function tableStyle() {
  return { width: '100%', minWidth: '760px', borderCollapse: 'collapse' as const, tableLayout: 'auto' as const }
}

function shortCommit(value?: string): string {
  return value ? value.slice(0, 8) : '—'
}

function stateLabel(state: string): string {
  return state.replaceAll('_', ' ')
}
