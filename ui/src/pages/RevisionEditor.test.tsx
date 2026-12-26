import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { BaseProvider, LightTheme } from 'baseui'
import { Client } from 'styletron-engine-monolithic'
import { Provider as StyletronProvider } from 'styletron-react'
import { afterEach, expect, test, vi } from 'vitest'
import type { RepoStatus } from '../api'
import { setCSRFToken } from '../authSession'
import ReposPage from './ReposPage'

const engine = new Client()
const repo = 'example.test/team/shared'
const version = 4
const configured = { repo, version, revisions: [{ selector: 'stable', ref: 'refs/heads/release/1' }] }
const indexed = {
  name: repo, clone_url: '', orphaned: false, is_fork: false, is_archived: false, is_public: true,
  last_index_job_state: 'unavailable', last_extraction_job_state: 'unavailable',
  last_caller_job_state: 'unavailable', last_resolver_job_state: 'unavailable',
  indexed_commit_hash: 'a'.repeat(40), indexed_revisions: [
    { selector: 'HEAD', branch: 'HEAD', commit: 'a'.repeat(40) },
    { selector: 'previous', branch: 'refs/tags/v0.9^{commit}', commit: 'b'.repeat(40) },
  ],
} satisfies RepoStatus
const yaml = `  "${repo}":\n    "next": "refs/tags/v1.0"\n    "stable": "refs/heads/release/1"\n`
const preview = { repo, version, yaml }
const previewURL = '/api/repo-revisions/preview'

function serve(config: unknown = configured, result: unknown = preview, status = 200) {
  setCSRFToken('test-token')
  const fetch = vi.fn(async (url: string, _init: RequestInit) => {
    if (url === '/api/repo-status') return Response.json([indexed])
    if (url === '/api/repo-revisions?repo=' + encodeURIComponent(repo)) return Response.json(config)
    if (url === previewURL) return Response.json(result, { status })
    throw new Error('Unexpected request ' + url)
  })
  vi.stubGlobal('fetch', fetch)
  return fetch
}

function page(isAdmin = true, revisionRepo = repo) {
  return <StyletronProvider value={engine}><BaseProvider theme={LightTheme}>
    <ReposPage isAdmin={isAdmin} revisionRepo={revisionRepo} />
  </BaseProvider></StyletronProvider>
}

afterEach(() => { cleanup(); vi.useRealTimers(); vi.unstubAllGlobals(); setCSRFToken() })

test('only admins can open an exact repository, and losing access drops the draft', async () => {
  const fetch = serve()
  const view = render(page(false))
  await screen.findByText(repo)
  expect(screen.queryByRole('link', { name: /Edit revisions/ })).toBeNull()
  view.rerender(page(true, ''))
  const link = await screen.findByRole('link', { name: 'Edit revisions for ' + repo })
  expect(link.getAttribute('href')).toBe('#/repos?revisions=' + encodeURIComponent(repo))
  expect(fetch.mock.calls.map(([url]) => url)).toEqual(['/api/repo-status'])
  view.rerender(page())
  await screen.findByDisplayValue('release/1')
  view.rerender(page(false))
  expect(screen.queryByDisplayValue('release/1')).toBeNull()
})

test('edits configured rules independently of the index and copies only a validated preview', async () => {
  const fetch = serve()
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.stubGlobal('navigator', { clipboard: { writeText } })
  render(page())
  await screen.findByDisplayValue('release/1')
  expect(screen.getByText(/previous/)).toBeTruthy()
  expect(screen.queryByLabelText('Selector 2')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Add revision' }))
  expect(document.activeElement).toBe(screen.getByLabelText('Selector 2'))
  fireEvent.change(screen.getByLabelText('Selector 2'), { target: { value: 'next' } })
  fireEvent.change(screen.getByLabelText('Type 2'), { target: { value: 'tag' } })
  fireEvent.change(screen.getByLabelText('Name 2'), { target: { value: 'v1.0' } })
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Copy YAML' }))
  expect(writeText).toHaveBeenCalledWith(yaml)
  const posts = fetch.mock.calls.filter(([, init]) => init.method === 'POST')
  expect(posts.map(([url]) => url)).toEqual([previewURL])
  const init = posts[0][1]
  expect(new Headers(init.headers).get('X-CSRF-Token')).toBe('test-token')
  expect(JSON.parse(String(init.body))).toEqual({
    repo, version, revisions: [...configured.revisions, { selector: 'next', ref: 'refs/tags/v1.0' }],
  })
  fireEvent.change(screen.getByLabelText('Name 2'), { target: { value: 'v2.0' } })
  expect(screen.queryByRole('button', { name: 'Copy YAML' })).toBeNull()
})

test('removing the last rule gives removal instructions instead of an empty mapping', async () => {
  const fetch = serve(configured, { ...preview, yaml: '' })
  render(page())
  fireEvent.click(await screen.findByRole('button', { name: 'Remove revision 1' }))
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  await screen.findByText(/Remove this repository/)
  const post = fetch.mock.calls.find(([url]) => url === previewURL)
  expect(JSON.parse(String(post?.[1].body))).toEqual({ repo, version, revisions: [] })
  expect(screen.queryByRole('button', { name: 'Copy YAML' })).toBeNull()
})

test('status polling neither resets a draft nor rereads the configuration', async () => {
  vi.useFakeTimers()
  const fetch = serve()
  render(page())
  await act(async () => { await vi.advanceTimersByTimeAsync(0) })
  fireEvent.change(screen.getByLabelText('Selector 1'), { target: { value: 'draft' } })
  await act(async () => { await vi.advanceTimersByTimeAsync(3000) })
  expect(screen.getByDisplayValue('draft')).toBeTruthy()
  expect(fetch.mock.calls.filter(([url]) => url === '/api/repo-status')).toHaveLength(2)
  expect(fetch.mock.calls.filter(([url]) => url.startsWith('/api/repo-revisions'))).toHaveLength(1)
})

test('a different repository cannot seed the editor', async () => {
  serve({ ...configured, repo: 'example.test/other/shared' })
  render(page())
  await screen.findByRole('alert')
  expect(screen.queryByDisplayValue('release/1')).toBeNull()
})

test('malformed index rows never seed a comparison or replace the configured draft', async () => {
  const fetch = serve()
  fetch.mockResolvedValueOnce(Response.json([{ ...indexed, indexed_revisions: [{ selector: 'unknown' }] }]))
  render(page())
  await screen.findByDisplayValue('release/1')
  expect(screen.getByRole('alert').textContent).toContain('Indexed revisions are inconsistent')
  expect(screen.queryByText('unknown')).toBeNull()
})

test('server validation feedback leaves the invalid selector available to correct', async () => {
  serve(configured, { detail: 'HEAD is reserved' }, 422)
  render(page())
  fireEvent.change(await screen.findByLabelText('Selector 1'), { target: { value: 'HEAD' } })
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  expect((await screen.findByRole('alert')).textContent).toContain('HEAD is reserved')
  expect(screen.getByDisplayValue('HEAD')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Copy YAML' })).toBeNull()
})

test.each([
  [200, { ...preview, version: version + 1 }],
  [200, { ...preview, repo: 'example.test/other/shared' }],
  [409, { detail: 'Configuration changed' }],
])('a mismatched or stale preview cannot be copied %#', async (status, result) => {
  serve(configured, result, status)
  render(page())
  fireEvent.change(await screen.findByLabelText('Selector 1'), { target: { value: 'new' } })
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  await screen.findByRole('alert')
  expect(screen.queryByRole('button', { name: 'Copy YAML' })).toBeNull()
})

test('a forbidden preview clears both the draft and the configuration', async () => {
  serve(configured, { detail: 'Forbidden' }, 403)
  render(page())
  fireEvent.change(await screen.findByLabelText('Selector 1'), { target: { value: 'draft' } })
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  await screen.findByRole('alert')
  expect(screen.queryByDisplayValue('draft')).toBeNull()
  expect(screen.queryByText('refs/heads/release/1')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Preview YAML' })).toBeNull()
})

test('a late preview cannot restore YAML for a draft that changed in flight', async () => {
  const fetch = serve()
  render(page())
  const selector = await screen.findByLabelText('Selector 1')
  let finish!: (value: Response) => void
  fetch.mockReturnValueOnce(new Promise<Response>(resolve => { finish = resolve }))
  fireEvent.click(screen.getByRole('button', { name: 'Preview YAML' }))
  fireEvent.change(selector, { target: { value: 'replacement' } })
  expect(fetch.mock.calls.find(([url]) => url === previewURL)?.[1].signal?.aborted).toBe(true)
  await act(async () => finish(Response.json(preview)))
  expect(screen.queryByRole('button', { name: 'Copy YAML' })).toBeNull()
  expect(screen.getByDisplayValue('replacement')).toBeTruthy()
})
