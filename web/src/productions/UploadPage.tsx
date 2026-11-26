import { useEffect, useRef, useState, type FormEvent } from 'react'
import { newId } from '../editor/scoreReducer'
import { Link, useNavigate } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import {
  completeSourceUpload,
  createProduction,
  putSource,
  requestSourceUpload,
  SOURCE_EXTENSIONS,
  type Language,
} from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'

type Stage = 'idle' | 'creating' | 'requesting' | 'uploading' | 'completing'

const STAGE_TEXT: Record<Exclude<Stage, 'idle'>, string> = {
  creating: 'Создание постановки…',
  requesting: 'Подготовка загрузки…',
  uploading: 'Загрузка файла',
  completing: 'Проверка файла на сервере…',
}

interface FieldErrors {
  title?: string
  file?: string
}

const ACCEPT = SOURCE_EXTENSIONS.join(',')

function extensionOf(name: string): string {
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(dot).toLowerCase() : ''
}

// Client checks are for convenience; the server decides size and type.
function validate(title: string, file: File | null): FieldErrors {
  const errors: FieldErrors = {}
  if (!title.trim()) errors.title = 'Укажите название.'
  if (!file) errors.file = 'Выберите файл.'
  else if (!(SOURCE_EXTENSIONS as readonly string[]).includes(extensionOf(file.name)))
    errors.file = `Недопустимый формат файла. Разрешены: ${SOURCE_EXTENSIONS.join(', ')}.`
  else if (file.size === 0) errors.file = 'Файл пуст.'
  return errors
}

function uploadErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    switch (err.status) {
      case 0:
        return 'Нет связи с сервером. Проверьте подключение и повторите.'
      case 409:
        if (err.code === 'production_id_in_use') {
          return 'Постановка из этой попытки уже создана с другими данными (предыдущий запрос дошёл до сервера). Откройте список постановок или перезагрузите страницу.'
        }
        return 'У этой постановки уже есть исходник или загрузка устарела. Начните заново.'
      case 413:
        return 'Файл слишком большой для загрузки.'
      case 422:
        if (err.code === 'invalid_filename' || err.code === 'invalid_content_type')
          return 'Сервер отклонил файл: недопустимое имя или тип.'
        if (err.code === 'invalid_size') return 'Сервер отклонил файл: недопустимый размер.'
        return 'Сервер отклонил данные. Проверьте название, исполнителя и язык.'
      case 403:
        return err.code === 'storage_rejected' ? 'Хранилище отклонило файл.' : 'Недостаточно прав.'
    }
    if (err.code === 'storage_rejected') return 'Хранилище отклонило файл.'
  }
  return 'Не удалось загрузить файл. Повторите попытку.'
}

export function UploadPage() {
  const navigate = useNavigate()
  const auth = useOptionalAuth()
  const [title, setTitle] = useState('')
  const [artist, setArtist] = useState('')
  const [language, setLanguage] = useState<Language>('ru')
  const [file, setFile] = useState<File | null>(null)
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [stage, setStage] = useState<Stage>('idle')
  const [percent, setPercent] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  // A production created by an earlier, interrupted attempt is reused.
  const createdId = useRef<string | null>(null)
  // One client-generated production id per form attempt: if the create
  // response is lost, the retry gets the same production, not a duplicate.
  const attemptId = useRef<string>(newId())
  const ctrl = useRef<AbortController | null>(null)

  useEffect(() => () => ctrl.current?.abort(), [])

  const busy = stage !== 'idle'

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    const errors = validate(title, file)
    setFieldErrors(errors)
    setError(null)
    setNotice(null)
    if (errors.title || errors.file || !file) return

    const abort = new AbortController()
    ctrl.current = abort
    const signal = abort.signal
    setPercent(0)
    try {
      let id = createdId.current
      if (!id) {
        setStage('creating')
        const production = await createProduction({ id: attemptId.current, title: title.trim(), artist: artist.trim(), language }, signal)
        id = production.id
        createdId.current = id
      }
      setStage('requesting')
      const ticket = await requestSourceUpload(
        id,
        { filename: file.name, content_type: file.type || 'application/octet-stream', size: file.size },
        signal,
      )
      setStage('uploading')
      await putSource(ticket, file, { signal, onProgress: setPercent })
      setStage('completing')
      await completeSourceUpload(id, ticket.key, signal)
      navigate(`/productions/${encodeURIComponent(id)}`)
    } catch (err) {
      if (isAbort(err)) {
        setNotice('Загрузка отменена.')
      } else if (err instanceof ApiError && err.status === 401 && err.code !== 'storage_rejected') {
        auth?.expire()
      } else {
        setError(uploadErrorText(err))
      }
    } finally {
      if (ctrl.current === abort) ctrl.current = null
      setStage('idle')
    }
  }

  return (
    <div className="page">
      <h1>Новая постановка</h1>
      <form className="card upload-form" onSubmit={submit} noValidate aria-describedby="upload-hint">
        <p id="upload-hint" className="muted">
          Файл загружается напрямую в хранилище. Размер и формат окончательно проверяет сервер.
        </p>
        <fieldset disabled={busy || createdId.current !== null}>
          <legend className="visually-hidden">Сведения о постановке</legend>
          <label htmlFor="up-title">Название</label>
          <input
            id="up-title"
            value={title}
            maxLength={500}
            required
            aria-invalid={!!fieldErrors.title}
            aria-describedby={fieldErrors.title ? 'up-title-error' : undefined}
            onChange={(e) => setTitle(e.target.value)}
          />
          {fieldErrors.title && (
            <p id="up-title-error" className="field-error">
              {fieldErrors.title}
            </p>
          )}
          <label htmlFor="up-artist">Исполнитель</label>
          <input id="up-artist" value={artist} maxLength={500} onChange={(e) => setArtist(e.target.value)} />
          <label htmlFor="up-language">Язык</label>
          <select id="up-language" value={language} onChange={(e) => setLanguage(e.target.value as Language)}>
            <option value="ru">Русский</option>
            <option value="en">Английский</option>
          </select>
        </fieldset>
        <label htmlFor="up-file">Файл исходника</label>
        <input
          id="up-file"
          type="file"
          accept={ACCEPT}
          disabled={busy}
          aria-invalid={!!fieldErrors.file}
          aria-describedby={fieldErrors.file ? 'up-file-error' : undefined}
          onChange={(e) => setFile(e.target.files?.[0] ?? null)}
        />
        {fieldErrors.file && (
          <p id="up-file-error" className="field-error">
            {fieldErrors.file}
          </p>
        )}

        {busy && (
          <div className="upload-stage" aria-live="polite">
            <p>{stage === 'uploading' ? `Загрузка файла: ${percent}%` : STAGE_TEXT[stage]}</p>
            {stage === 'uploading' && (
              <div
                className="progress"
                role="progressbar"
                aria-label="Загрузка файла"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={percent}
              >
                <div className="progress-fill" style={{ width: `${percent}%` }} />
              </div>
            )}
          </div>
        )}
        {error && (
          <p role="alert" className="form-error">
            {error}
          </p>
        )}
        {notice && (
          <p role="status" className="muted">
            {notice}
          </p>
        )}
        {createdId.current && !busy && (
          <p className="muted">
            Постановка уже создана. <Link to={`/productions/${createdId.current}`}>Открыть постановку</Link>
          </p>
        )}
        <div className="actions">
          <button type="submit" className="primary" disabled={busy}>
            Загрузить
          </button>
          {busy && (
            <button type="button" className="danger" onClick={() => ctrl.current?.abort()}>
              Отменить загрузку
            </button>
          )}
        </div>
      </form>
    </div>
  )
}
