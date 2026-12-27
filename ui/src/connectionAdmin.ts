import { isRecord, isSafeCount, request, type Schemas } from './api'
import { csrfHeaders } from './authSession'

export type ConnectionAdmin = Schemas['ConnectionAdmin']
export type ConnectionSource = Schemas['ConnectionSource']
export type ManagedConnection = Schemas['ManagedConnection']
export type ConnectionEdit = Schemas['ConnectionEdit']
export type ConnectionPreview = Schemas['ConnectionPreview']
export type SavedConnection = Schemas['SavedConnection']

export const MAX_CONNECTIONS = 256
export const CONNECTION_NAME = /^[a-z0-9-]{1,64}$/
const encoded = new TextEncoder()

export class ConnectionError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

export function accessLost(cause: unknown) {
  return cause instanceof ConnectionError && [401, 403, 404].includes(cause.status)
}

// Never surface raw responses, including proxy errors or rejected inputs.
async function read(url: string, signal: AbortSignal, edit?: ConnectionEdit): Promise<unknown> {
  const res = await request(url, {
    cache: 'no-store', signal,
    ...(edit && { method: 'POST', headers: { 'Content-Type': 'application/json', ...csrfHeaders() }, body: JSON.stringify(edit) }),
  })
  if (res.ok) return res.json()
  switch (res.status) {
    case 401: case 403: case 404:
      throw new ConnectionError(res.status, 'Connection management requires administrator access and operator approval.')
    case 409:
      throw new ConnectionError(409, 'The configuration or preview changed. Copy any edits you want to keep before reloading.')
    case 413: case 422:
      throw new ConnectionError(res.status, 'Check the connection name, approved source and filters. Names owned by YAML are reserved.')
    default:
      throw new ConnectionError(res.status, 'Connection request failed. Try again.')
  }
}

function text(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0 && !/\p{Cc}/u.test(value)
}

function name(value: unknown): value is string {
  return typeof value === 'string' && CONNECTION_NAME.test(value)
}

function source(value: unknown): value is ConnectionSource {
  return isRecord(value) && name(value.name) && text(value.type) && ['git', 'github', 'gitlab', 'gitea'].includes(value.type) &&
    typeof value.local === 'boolean' && (!value.local || value.type === 'git') && typeof value.authenticated === 'boolean' &&
    text(value.target) && !value.target.includes('$') && !/:\/\/[^/]*@/.test(value.target) &&
    Array.isArray(value.scope) && value.scope.every(text) && Array.isArray(value.exclude_repos) && value.exclude_repos.every(text) &&
    typeof value.exclude_archived === 'boolean' && typeof value.exclude_forks === 'boolean'
}

export function validExclusions(patterns: string[]) {
  return patterns.length <= 32 && patterns.every(p => text(p) && !p.includes('$') && encoded.encode(p).length <= 256)
}

function connection(value: unknown, sources: Map<string, ConnectionSource>): value is ManagedConnection {
  if (!isRecord(value) || !name(value.name) || !name(value.source)) return false
  const approved = sources.get(value.source)
  return !!approved && (value.watch === undefined || typeof value.watch === 'boolean') && (!value.watch || approved.local) &&
    (value.exclude_archived === undefined || typeof value.exclude_archived === 'boolean') &&
    (value.exclude_forks === undefined || typeof value.exclude_forks === 'boolean') &&
    (value.exclude_repos === undefined || (Array.isArray(value.exclude_repos) && validExclusions(value.exclude_repos))) &&
    (approved.type !== 'git' || (!value.exclude_archived && !value.exclude_forks && !value.exclude_repos?.length))
}

export async function fetchConnections(signal: AbortSignal): Promise<ConnectionAdmin> {
  const data = await read('/api/connections', signal)
  const invalid = new Error('Invalid managed connection configuration.')
  if (!isRecord(data) || !isSafeCount(data.version) || data.version < 1 || !text(data.edit_token) ||
      typeof data.cleanup_orphans !== 'boolean' || !Array.isArray(data.sources) || !data.sources.length ||
      data.sources.length > MAX_CONNECTIONS || !data.sources.every(source)) throw invalid
  const sources = new Map(data.sources.map(item => [item.name, item]))
  if (sources.size !== data.sources.length || !Array.isArray(data.connections) || data.connections.length > MAX_CONNECTIONS ||
      !data.connections.every(row => connection(row, sources)) || new Set(data.connections.map(row => row.name)).size !== data.connections.length ||
      typeof data.yaml !== 'string' || encoded.encode(data.yaml).length > 4 << 20 ||
      (data.connections.length ? !data.yaml.trim() : data.yaml !== '')) throw invalid
  return { version: data.version, edit_token: data.edit_token, cleanup_orphans: data.cleanup_orphans,
    sources: data.sources, connections: data.connections, yaml: data.yaml }
}

function repos(value: unknown): value is string[] {
  return Array.isArray(value) && value.length <= 10_000 && value.every(repo => text(repo) && encoded.encode(repo).length <= 1024)
}

export async function previewConnection(edit: ConnectionEdit, cleanup: boolean, signal: AbortSignal): Promise<ConnectionPreview> {
  const data = await read('/api/connections/preview', signal, edit)
  if (!isRecord(data) || data.action !== edit.action || data.name !== edit.connection.name || data.version !== edit.version ||
      data.cleanup_orphans !== cleanup || !text(data.preview_token) ||
      (data.watcher !== 'start' && data.watcher !== 'stop' && data.watcher !== 'restart' && data.watcher !== 'unchanged') ||
      !repos(data.discovered) || !repos(data.shared) || !repos(data.released) ||
      (edit.action === 'remove' && data.discovered.length > 0) ||
      new Set([...data.discovered, ...data.shared, ...data.released]).size !== data.discovered.length + data.shared.length + data.released.length) {
    throw new Error('Invalid discovery preview.')
  }
  return { version: data.version, action: edit.action, name: data.name, watcher: data.watcher, cleanup_orphans: cleanup,
    preview_token: data.preview_token, discovered: data.discovered, released: data.released, shared: data.shared }
}

export async function saveConnection(edit: ConnectionEdit, signal: AbortSignal): Promise<SavedConnection> {
  const data = await read('/api/connections/save', signal, edit)
  if (!isRecord(data) || data.action !== edit.action || data.name !== edit.connection.name ||
      (data.scheduling !== 'scheduled' && data.scheduling !== 'deferred' && data.scheduling !== 'retiring' &&
       data.scheduling !== 'configured' && data.scheduling !== 'unchanged') ||
      (data.scheduling === 'retiring' && edit.action !== 'remove') ||
      !isSafeCount(data.version) || data.version !== edit.version + (data.scheduling === 'unchanged' ? 0 : 1) ||
      typeof data.durability_uncertain !== 'boolean') throw new Error('Invalid save confirmation.')
  return { action: edit.action, name: data.name, version: data.version,
    scheduling: data.scheduling, durability_uncertain: data.durability_uncertain }
}

export async function fetchDiscoveryStatus(signal: AbortSignal) {
  const data = await read('/api/reload-status', signal)
  const state = isRecord(data) ? data.reconciliation : undefined
  if (!isRecord(data) || !isSafeCount(data.active_generation) || !isSafeCount(data.pending_sync_retries) ||
      !isRecord(state) || !isSafeCount(state.generation) || state.generation !== data.active_generation ||
      !isSafeCount(state.pending_discovery) || !isSafeCount(state.failed_discovery) || state.failed_discovery > state.pending_discovery ||
      typeof state.discovery_running !== 'boolean' || !isSafeCount(state.cleanup_retries) ||
      !text(state.retirement) || !['idle', 'pending', 'running', 'retrying'].includes(state.retirement) ||
      !text(state.cleanup) || !['disabled', 'idle', 'waiting_discovery', 'pending', 'running', 'retrying'].includes(state.cleanup)) {
    throw new Error('Discovery status is unavailable.')
  }
  return { version: data.active_generation, retries: data.pending_sync_retries, running: state.discovery_running,
    pending: state.pending_discovery, failed: state.failed_discovery, retirement: state.retirement,
    cleanup: state.cleanup, cleanupRetries: state.cleanup_retries }
}
