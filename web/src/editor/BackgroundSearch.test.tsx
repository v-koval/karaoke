import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { BackgroundSearch } from './BackgroundSearch'

const PROD = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
const STATUS = 'GET /v1/image-search/status'
const SEARCH_PATH = `/v1/productions/${PROD}/background-search`
const PICK_PATH = `/v1/productions/${PROD}/background-pick`
const SEARCH = `POST ${SEARCH_PATH}`
const PICK = `POST ${PICK_PATH}`
const NEW_COVER = '4d3c2b1a-0f9e-4d8c-9b7a-6f5e4d3c2b1a'

const cand = (token: string, source: string, title: string, credit = '') => ({
  token, source, thumbnail: `data:image/jpeg;base64,${token}`, width: 1000, height: 1000,
  title, credit, license: credit ? 'by' : '', landing_url: '',
})
const ALBUM = cand('a1', 'coverartarchive', 'Альбом')
const DEEZER = cand('a2', 'deezer', 'Сингл')
const OPEN = cand('o1', 'openverse', 'Берёзы', 'Иван · CC BY 2.0')
const pickOk = {
  status: 201,
  body: {
    cover: { id: NEW_COVER, production_id: PROD, mime: 'image/jpeg', size_bytes: 1, sha256: 'x', width: 1000, height: 1000, created_at: '' },
    created: true,
    source: { source: 'deezer', title: 'Сингл', credit: '', license: '', landing_url: '' },
  },
}
const enabled = { [STATUS]: { status: 200, body: { enabled: true } } }

const onPicked = vi.fn<(id: string) => void | Promise<void>>()

async function setup(routes: Record<string, RouteReply | RouteReply[]>) {
  const fetchMock = stubFetch(routes)
  const user = userEvent.setup()
  const view = render(<BackgroundSearch productionId={PROD} onPicked={onPicked} />)
  return { fetchMock, user, view }
}

async function searchWith(results: RouteReply | RouteReply[], extra: Record<string, RouteReply | RouteReply[]> = {}) {
  const s = await setup({ ...enabled, [SEARCH]: results, ...extra })
  await s.user.click(await screen.findByRole('button', { name: 'Найти фон' }))
  return s
}

afterEach(() => {
  onPicked.mockReset()
  vi.unstubAllGlobals()
})

describe('BackgroundSearch', () => {
  it('renders nothing when the search is disabled on the server', async () => {
    const { fetchMock, view } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await waitFor(() => expect(callsTo(fetchMock, 'GET', '/v1/image-search/status')).toHaveLength(1))
    await waitFor(() => expect(view.container).toBeEmptyDOMElement())
  })

  it('shows the panel after an enabled status (control for the hidden cases)', async () => {
    await setup(enabled)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Найти фон' })).toBeInTheDocument())
  })

  it('renders nothing when the status request fails', async () => {
    const { fetchMock, view } = await setup({ [STATUS]: { status: 500, body: {} } })
    await waitFor(() => expect(callsTo(fetchMock, 'GET', '/v1/image-search/status')).toHaveLength(1))
    expect(view.container).toBeEmptyDOMElement()
  })

  it('shows the button with the privacy note and searches only on click', async () => {
    const { fetchMock } = await setup({ ...enabled, [SEARCH]: { status: 200, body: { album: [], by_title: [] } } })
    expect(await screen.findByRole('button', { name: 'Найти фон' })).toBeEnabled()
    expect(screen.getByText('Название и исполнитель будут отправлены в MusicBrainz, Deezer и Openverse.')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', SEARCH_PATH)).toHaveLength(0)
  })

  it('renders both groups with thumbnails, the Openverse credit and «Ничего не найдено» for an empty group', async () => {
    await searchWith({ status: 200, body: { album: [ALBUM, DEEZER], by_title: [OPEN] } })
    const album = await screen.findByRole('group', { name: 'Обложка альбома' })
    const byTitle = screen.getByRole('group', { name: 'По названию' })
    const a = within(album).getByAltText('Альбом — Cover Art Archive')
    expect(a).toHaveAttribute('src', 'data:image/jpeg;base64,a1')
    expect(a.closest('button')).not.toBeNull()
    expect(within(album).getByAltText('Сингл — Deezer')).toBeInTheDocument()
    const o = within(byTitle).getByAltText('Берёзы — Openverse')
    expect(o.closest('button')).toHaveTextContent('Иван · CC BY 2.0')
    expect(screen.queryByText('Ничего не найдено')).toBeNull()
  })

  it('says «Ничего не найдено» in each empty group', async () => {
    await searchWith({ status: 200, body: { album: [], by_title: [] } })
    const album = await screen.findByRole('group', { name: 'Обложка альбома' })
    expect(within(album).getByText('Ничего не найдено')).toBeInTheDocument()
    expect(within(screen.getByRole('group', { name: 'По названию' })).getByText('Ничего не найдено')).toBeInTheDocument()
  })

  it('disables the button with «Поиск…» while searching', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    await searchWith(() => slow)
    const busy = screen.getByRole('button', { name: 'Поиск…' })
    expect(busy).toBeDisabled()
    release(json(200, { album: [ALBUM], by_title: [] }))
    expect(await screen.findByRole('button', { name: 'Найти фон' })).toBeEnabled()
  })

  it('picks a candidate by its token and reports the new cover', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    const { fetchMock, user } = await searchWith({ status: 200, body: { album: [ALBUM, DEEZER], by_title: [] } }, { [PICK]: () => slow })
    await user.click(await screen.findByAltText('Сингл — Deezer'))
    expect(await screen.findByText('Сохранение…')).toBeInTheDocument()
    expect(screen.getByAltText('Альбом — Cover Art Archive').closest('button')).toBeDisabled()
    expect(onPicked).not.toHaveBeenCalled()
    release(json(pickOk.status, pickOk.body))
    await waitFor(() => expect(onPicked).toHaveBeenCalledWith(NEW_COVER))
    const [call] = callsTo(fetchMock, 'POST', PICK_PATH)
    expect(JSON.parse(String((call[1] as RequestInit).body))).toEqual({ token: 'a2' })
    expect(screen.queryByText('Сохранение…')).toBeNull()
  })

  const searchErrors: Array<[string, RouteReply, string]> = [
    ['rate limit', { status: 429, body: { code: 'rate_limited', message: 'x' } }, 'Слишком часто. Подождите несколько секунд.'],
    ['unavailable', { status: 502, body: { code: 'image_search_unavailable', message: 'x' } }, 'Сервисы поиска недоступны. Попробуйте позже.'],
    ['any 5xx', { status: 503, body: {} }, 'Сервисы поиска недоступны. Попробуйте позже.'],
    ['network', () => Promise.reject(new TypeError('Failed to fetch')), 'Нет связи с сервером.'],
  ]
  it.each(searchErrors)('alerts on a search error: %s', async (_name, reply, text) => {
    await searchWith(reply)
    expect(await screen.findByRole('alert')).toHaveTextContent(text)
    expect(screen.getByRole('button', { name: 'Найти фон' })).toBeEnabled()
  })

  it('hides the panel when the server says the search is disabled', async () => {
    const { view } = await searchWith({ status: 404, body: { code: 'image_search_disabled', message: 'x' } })
    await waitFor(() => expect(view.container).toBeEmptyDOMElement())
  })

  const pickErrors: Array<[string, RouteReply, string]> = [
    ['rate limit', { status: 429, body: { code: 'rate_limited', message: 'x' } }, 'Слишком часто. Подождите несколько секунд.'],
    ['stale token', { status: 400, body: { code: 'invalid_token', message: 'x' } }, 'Результаты устарели. Найдите снова.'],
    ['download failed', { status: 502, body: { code: 'image_download_failed', message: 'x' } }, 'Не удалось скачать изображение. Выберите другое.'],
    ['invalid image', { status: 422, body: { code: 'invalid_image', message: 'x' } }, 'Изображение не подходит. Выберите другое.'],
    ['too large', { status: 422, body: { code: 'image_too_large', message: 'x' } }, 'Изображение не подходит. Выберите другое.'],
    ['network', () => Promise.reject(new TypeError('Failed to fetch')), 'Нет связи с сервером.'],
  ]
  it.each(pickErrors)('alerts on a pick error: %s', async (_name, reply, text) => {
    const { user } = await searchWith({ status: 200, body: { album: [ALBUM], by_title: [] } }, { [PICK]: reply })
    await user.click(await screen.findByAltText('Альбом — Cover Art Archive'))
    expect(await screen.findByRole('alert')).toHaveTextContent(text)
    expect(onPicked).not.toHaveBeenCalled()
  })

  it('keeps «Сохранение…» until onPicked has finished and then focuses «Найти фон»', async () => {
    let finish: () => void = () => {}
    onPicked.mockImplementation(() => new Promise<void>((r) => (finish = r)))
    const { user } = await searchWith({ status: 200, body: { album: [ALBUM], by_title: [] } }, { [PICK]: pickOk })
    await user.click(await screen.findByAltText('Альбом — Cover Art Archive'))
    await waitFor(() => expect(onPicked).toHaveBeenCalledWith(NEW_COVER))
    expect(screen.getByText('Сохранение…')).toBeInTheDocument()
    finish()
    await waitFor(() => expect(screen.queryByText('Сохранение…')).toBeNull())
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Найти фон' }))
  })

  it('shows only candidates with inlined image thumbnails', async () => {
    await searchWith({
      status: 200,
      body: {
        album: [{ ...ALBUM, thumbnail: 'https://coverartarchive.org/x.jpg' }, DEEZER],
        by_title: [{ ...OPEN, thumbnail: 'data:text/html;base64,AA' }],
      },
    })
    expect(await screen.findByAltText('Сингл — Deezer')).toBeInTheDocument()
    expect(screen.queryByAltText('Альбом — Cover Art Archive')).toBeNull()
    expect(within(screen.getByRole('group', { name: 'По названию' })).getByText('Ничего не найдено')).toBeInTheDocument()
  })

  it('aborts the search on unmount and never reports anything', async () => {
    let signal: AbortSignal | undefined
    const { fetchMock, user, view } = await setup(enabled)
    const routed = fetchMock.getMockImplementation()!
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init: RequestInit = {}) => {
      if (String(input) === SEARCH_PATH) {
        signal = init.signal ?? undefined
        return new Promise<Response>(() => {})
      }
      return routed(input, init)
    })
    await user.click(await screen.findByRole('button', { name: 'Найти фон' }))
    await waitFor(() => expect(signal).toBeDefined())
    view.unmount()
    expect(signal!.aborted).toBe(true)
    expect(onPicked).not.toHaveBeenCalled()
  })

  it('aborts the pick on unmount and never reports it', async () => {
    let signal: AbortSignal | undefined
    let release: (r: Response) => void = () => {}
    const { fetchMock, user, view } = await searchWith({ status: 200, body: { album: [ALBUM], by_title: [] } })
    const routed = fetchMock.getMockImplementation()!
    fetchMock.mockImplementation(async (input: RequestInfo | URL, init: RequestInit = {}) => {
      if (String(input) === PICK_PATH) {
        signal = init.signal ?? undefined
        return new Promise<Response>((r) => (release = r))
      }
      return routed(input, init)
    })
    await user.click(await screen.findByAltText('Альбом — Cover Art Archive'))
    await waitFor(() => expect(signal).toBeDefined())
    view.unmount()
    expect(signal!.aborted).toBe(true)
    release(json(pickOk.status, pickOk.body))
    await new Promise((r) => setTimeout(r, 20))
    expect(onPicked).not.toHaveBeenCalled()
  })

  it('drops stale results after an invalid token and focuses «Найти фон»', async () => {
    const { user } = await searchWith(
      { status: 200, body: { album: [ALBUM], by_title: [] } },
      { [PICK]: { status: 400, body: { code: 'invalid_token', message: 'x' } } },
    )
    await user.click(await screen.findByAltText('Альбом — Cover Art Archive'))
    await screen.findByRole('alert')
    expect(screen.queryByAltText('Альбом — Cover Art Archive')).toBeNull()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Найти фон' }))
  })

  it('hides the panel when a pick says the search is disabled', async () => {
    const { user, view } = await searchWith(
      { status: 200, body: { album: [ALBUM], by_title: [] } },
      { [PICK]: { status: 404, body: { code: 'image_search_disabled', message: 'x' } } },
    )
    await user.click(await screen.findByAltText('Альбом — Cover Art Archive'))
    await waitFor(() => expect(view.container).toBeEmptyDOMElement())
  })
})
