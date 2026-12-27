import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { BaseProvider, LightTheme } from 'baseui'
import { Client } from 'styletron-engine-monolithic'
import { Provider as StyletronProvider } from 'styletron-react'
import { afterEach, expect, test, vi } from 'vitest'
import App from '../App'
import { AuthProvider } from '../auth'
import { notifyAuthRequired, setCSRFToken } from '../authSession'
import { replaceRoute } from '../router'
import type { ConnectionAdmin, ConnectionEdit, ConnectionSource, ManagedConnection } from '../connectionAdmin'

const engine = new Client()
const path = '/repos/connections'
const api = '/api/connections'
const local: ConnectionSource = {
  name: 'project', type: 'git', local: true, authenticated: false, target: 'local/shared', scope: [],
  exclude_repos: [], exclude_forks: false, exclude_archived: false,
}
const host: ConnectionSource = {
  ...local, name: 'work', type: 'github', target: 'github.com', local: false, authenticated: true,
  scope: ['org/acme'], exclude_archived: true, exclude_repos: ['acme/archive-*'],
}
const entry = { name: 'catalog', source: 'project', watch: true }
const yaml = 'bindings:\n  - name: catalog\n    source: project\n    watch: true\n'
const base: ConnectionAdmin = {
  version: 3, edit_token: 'epoch', cleanup_orphans: false,
  sources: [local, host], connections: [entry], yaml,
}
const status = {
  active_generation: 3, pending_sync_retries: 0,
  reconciliation: { generation: 3, pending_discovery: 0, failed_discovery: 0, discovery_running: false,
    cleanup_retries: 0, retirement: 'idle', cleanup: 'disabled' },
}
const edit = '?action=edit&name=catalog'
const remove = '?action=remove&name=catalog'

function open(route: string, opts: { admin?: boolean; enabled?: boolean; config?: ConnectionAdmin } = {}) {
  const server = {
    admin: opts.admin ?? true,
    config: opts.config ?? base,
    status,
    preview: async ({ action, connection, version }: ConnectionEdit) => Response.json({
      action, name: connection.name, version, cleanup_orphans: server.config.cleanup_orphans,
      watcher: action === 'add' ? 'start' : 'stop', discovered: action === 'remove' ? [] : ['local/shared'],
      shared: action === 'add' ? [] : ['example.test/shared'], released: action === 'add' ? [] : ['example.test/old'],
      preview_token: 'preview-1',
    }),
    save: async ({ action, connection, version }: ConnectionEdit) => {
      const connections = action === 'remove' ? [] : [connection]
      server.config = { ...server.config, version: version + 1, edit_token: 'updated', connections, yaml: connections.length ? yaml : '' }
      return Response.json({ action, name: connection.name, version: version + 1, durability_uncertain: false,
        scheduling: action === 'remove' ? 'retiring' : 'scheduled' })
    },
  }
  const fetch = vi.fn(async (url: string, init: RequestInit) => {
    if (url === '/api/auth/status') return Response.json({
      authenticated: true, auth_required: true, setup_required: false, oidc_enabled: false, password_enabled: true,
      user: { id: 'operator', email: 'admin@example.test', is_admin: server.admin }, csrf_token: 'csrf',
    })
    if (url === '/api/version') return Response.json({ capabilities: opts.enabled === false ? [] : ['managed_connections'] })
    if (url === '/api/repo-status') return Response.json([])
    if (url === api) return Response.json(server.config)
    if (url === '/api/reload-status') return Response.json(server.status)
    if (url === api + '/preview') return server.preview(JSON.parse(String(init.body)))
    if (url === api + '/save') return server.save(JSON.parse(String(init.body)))
    throw new Error('Unexpected request')
  })
  vi.stubGlobal('fetch', fetch)
  window.history.replaceState(null, '', '#' + route)
  render(<StyletronProvider value={engine}><BaseProvider theme={LightTheme}><AuthProvider><App /></AuthProvider></BaseProvider></StyletronProvider>)
  return { server, fetch, posts: () => fetch.mock.calls.filter(([, init]) => init.method === 'POST') }
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); setCSRFToken() })

const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const change = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

test.each([{ admin: false, enabled: true }, { admin: true, enabled: false }])('route and entry point honor role and capability %j', async opts => {
  const { fetch } = open(path, opts)
  await screen.findByText(opts.admin ? /Connection management is not available/ : /Administrator access is required/)
  await act(async () => replaceRoute('/repos'))
  await screen.findByText(/No repositories/)
  expect(screen.queryByText('Manage connections')).toBeNull()
  expect(fetch.mock.calls.some(([url]) => url === api)).toBe(false)
})

test('the first repository can be added from an empty Repos page and saved only against its preview', async () => {
  const { posts, fetch } = open('/repos', { config: { ...base, connections: [], yaml: '' } })
  expect((await screen.findByRole('link', { name: 'Manage connections' })).getAttribute('href')).toBe('#' + path)
  await act(async () => replaceRoute(path))
  await screen.findByText('No browser-managed connections')
  expect(screen.getByRole('link', { name: 'Add connection' }).getAttribute('href')).toBe('#' + path + '?action=add')
  await act(async () => replaceRoute(path, { action: 'add' }))
  await screen.findByLabelText('Connection name')
  change('Connection name', 'catalog')
  change('Approved source', 'project')
  fireEvent.click(screen.getByLabelText(/Watch for local/))
  expect(screen.queryByRole('button', { name: 'Save connection' })).toBeNull()
  await click('Preview changes')
  await screen.findByText(/Start local watcher/)
  expect(screen.getByText(/Git preview uses the configured identity/)).toBeTruthy()
  await click('Save connection')
  await screen.findByText(/Discovery entered the queue/)
  await screen.findByRole('link', { name: 'Edit catalog' })
  expect(fetch.mock.calls.filter(([url]) => url === api)).toHaveLength(3)
  expect(posts().map(([url]) => url)).toEqual([api + '/preview', api + '/save'])
  const draft = { version: 3, edit_token: 'epoch', action: 'add', connection: entry }
  expect(posts().map(([, init]) => JSON.parse(String(init.body)))).toEqual([draft, { ...draft, preview_token: 'preview-1' }])
  for (const [, init] of posts()) expect(new Headers(init.headers).get('X-CSRF-Token')).toBe('csrf')
})

test('a new source resets local watching and can only narrow inherited filters', async () => {
  const { posts } = open(path + edit)
  expect((await screen.findByLabelText('Connection name') as HTMLInputElement).disabled).toBe(true)
  change('Approved source', 'work')
  expect(screen.queryByLabelText(/Watch for local/)).toBeNull()
  expect((screen.getByLabelText(/Exclude archived/) as HTMLInputElement).disabled).toBe(true)
  fireEvent.click(screen.getByLabelText('Exclude forks'))
  change('Additional repository exclusions', 'acme/old\nacme/demo-*')
  await click('Preview changes')
  expect((await screen.findByRole('heading', { name: /Change preview/ }))).toBe(document.activeElement)
  expect(screen.getByText(/Always excluded/).textContent).toContain('acme/archive-*')
  expect(JSON.parse(String(posts()[0][1].body)).connection).toEqual({
    name: 'catalog', source: 'work', exclude_forks: true, exclude_repos: ['acme/old', 'acme/demo-*'],
  })
  change('Additional repository exclusions', '${FORBIDDEN}')
  expect(screen.queryByRole('button', { name: 'Save connection' })).toBeNull()
  expect((screen.getByRole('button', { name: 'Preview changes' }) as HTMLButtonElement).disabled).toBe(true)
})

test.each([false, true])('removal requires typed confirmation and shows shared claims and cleanup %j', async cleanup_orphans => {
  const { posts } = open(path + remove, { config: { ...base, cleanup_orphans } })
  await click('Preview changes')
  await screen.findByText('example.test/shared')
  expect(screen.getByText('example.test/old')).toBeTruthy()
  expect(screen.getByText(cleanup_orphans ? /Cleanup is enabled/ : /Cleanup is disabled/)).toBeTruthy()
  const label = 'Type catalog to confirm removal'
  change(label, 'Catalog')
  await click('Remove connection')
  expect(posts()).toHaveLength(1)
  change(label, 'catalog')
  await click('Remove connection')
  await screen.findByText(/Removed in configuration/)
  expect(JSON.parse(String(posts()[1][1].body))).toEqual({ action: 'remove', connection: entry, version: 3,
    edit_token: 'epoch', preview_token: 'preview-1', confirm_remove: 'catalog' })
  await screen.findByText('No browser-managed connections')
})

test('export uses the current bindings and server-wide status refresh leaves configuration intact', async () => {
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.stubGlobal('navigator', { clipboard: { writeText } })
  const { server, fetch } = open(path)
  await screen.findByText(/No discovery running/)
  fireEvent.click(screen.getByText('Export current connections as YAML'))
  await click('Copy YAML')
  expect(writeText).toHaveBeenCalledWith(yaml)
  server.status = { ...status, reconciliation: { ...status.reconciliation, pending_discovery: 2, failed_discovery: 1 } }
  await click('Refresh status')
  await screen.findByText(/pending discoveries failed/)
  expect(fetch.mock.calls.filter(([url]) => url === api)).toHaveLength(1)
})

test.each([['stale', 409], ['unconfirmed', 503], ['crossed', 200]] as const)('%s save blocks another attempt and retains the draft', async (_, status) => {
  const { server } = open(path + edit)
  server.save = async () => Response.json({ action: 'edit', name: 'someone-else', version: 4, scheduling: 'scheduled',
    durability_uncertain: false, detail: 'secret-canary' }, { status })
  await click('Preview changes')
  await click('Save connection')
  await screen.findByRole('alert')
  expect(document.body.textContent).not.toContain('secret-canary')
  expect((screen.getByRole('button', { name: 'Preview changes' }) as HTMLButtonElement).disabled).toBe(true)
  expect(screen.getByDisplayValue('catalog')).toBeTruthy()
  await click('Reload draft')
  await screen.findByLabelText('Approved source')
  expect(screen.queryByRole('alert')).toBeNull()
})

test('a rejected preview drops private configuration without exposing server errors', async () => {
  const { server } = open(path + edit)
  server.preview = async () => Response.json({ detail: 'secret-canary' }, { status: 403 })
  await click('Preview changes')
  await screen.findByRole('alert')
  expect(screen.queryByDisplayValue('catalog')).toBeNull()
  expect(document.body.textContent).not.toContain('secret-canary')
})

test('loss of the admin role unmounts the draft and any pending preview', async () => {
  const { server, posts } = open(path + edit)
  server.preview = async () => new Promise<Response>(() => {})
  await click('Preview changes')
  server.admin = false
  await act(async () => notifyAuthRequired())
  await screen.findByText(/Administrator access is required/)
  expect(screen.queryByDisplayValue('catalog')).toBeNull()
  expect(posts()[0][1].signal?.aborted).toBe(true)
})

test.each([{ name: 'crossed' }, { version: 8 }, { shared: ['local/shared'] }, { cleanup_orphans: true }])('rejects a crossed preview %j', async patch => {
  const { server } = open(path + edit)
  const preview = server.preview
  server.preview = async edit => Response.json({ ...await (await preview(edit)).json(), ...patch })
  await click('Preview changes')
  await screen.findByRole('alert')
  expect(screen.queryByRole('button', { name: 'Save connection' })).toBeNull()
})

test.each([{ ...entry, source: 'unknown' }, { ...entry, watch: true, source: 'work' }, { ...entry, exclude_forks: true }])('refuses malformed active bindings %j', async (row: ManagedConnection) => {
  open(path, { config: { ...base, connections: [row] } })
  await screen.findByRole('alert')
  expect(screen.queryByRole('link', { name: 'Edit catalog' })).toBeNull()
})
