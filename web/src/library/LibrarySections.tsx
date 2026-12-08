import { useEffect, useRef, useState, type RefObject } from 'react'
import type { CatalogItem } from '../api/catalog'
import type { HistoryItem } from '../api/library'
import { CatalogRow } from '../catalog/CatalogRow'

type Props = {
  favorites: CatalogItem[]
  history: HistoryItem[]
  favoritesLoading: boolean
  historyLoading: boolean
  favoritesError: boolean
  historyError: boolean
  favoritesNextCursor: string | null
  historyNextCursor: string | null
  favoritesAppendPending: boolean
  historyAppendPending: boolean
  favoritesAppendError: boolean
  historyAppendError: boolean
  historyActionError: 'delete' | 'clear' | null
  pendingFavorites: Set<string>
  onToggleFavorite: (item: CatalogItem) => void
  onDeleteHistory: (productionID: string) => void
  onClearHistory: () => void
  onLoadMoreFavorites: () => void
  onLoadMoreHistory: () => void
}

type ConfirmationProps = {
  question: string
  confirmLabel: string
  returnFocus: RefObject<HTMLButtonElement | null>
  onConfirm: () => void
  onCancel: () => void
}

function HistoryConfirmation({ question, confirmLabel, returnFocus, onConfirm, onCancel }: ConfirmationProps) {
  const confirmButton = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    const trigger = returnFocus.current
    confirmButton.current?.focus()
    return () => {
      if (trigger?.isConnected) trigger.focus()
    }
  }, [returnFocus])

  return (
    <div
      className="confirm catalog-confirm"
      role="group"
      aria-label={question}
      onKeyDown={(event) => {
        if (event.key === 'Escape') {
          event.preventDefault()
          onCancel()
        }
      }}
    >
      <p>{question}</p>
      <button ref={confirmButton} type="button" className="danger" onClick={onConfirm}>
        {confirmLabel}
      </button>
      <button type="button" onClick={onCancel}>
        Отмена
      </button>
    </div>
  )
}

export function LibrarySections({
  favorites,
  history,
  favoritesLoading,
  historyLoading,
  favoritesError,
  historyError,
  favoritesNextCursor,
  historyNextCursor,
  favoritesAppendPending,
  historyAppendPending,
  favoritesAppendError,
  historyAppendError,
  historyActionError,
  pendingFavorites,
  onToggleFavorite,
  onDeleteHistory,
  onClearHistory,
  onLoadMoreFavorites,
  onLoadMoreHistory,
}: Props) {
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null)
  const [confirmClear, setConfirmClear] = useState(false)
  const returnFocus = useRef<HTMLButtonElement | null>(null)
  const recentHeading = useRef<HTMLHeadingElement>(null)

  // A confirmed delete or clear removes the button that opened the confirmation once the server
  // answers; keep keyboard focus in the section instead of dropping it to the document body.
  useEffect(() => {
    const trigger = returnFocus.current
    if (!trigger || trigger.isConnected) return
    returnFocus.current = null
    if (document.activeElement === null || document.activeElement === document.body) recentHeading.current?.focus()
  }, [history])

  return (
    <div className="library-sections">
      <section className="library-section" aria-labelledby="recent-title">
        <div className="library-section-header">
          <h2 id="recent-title" ref={recentHeading} tabIndex={-1}>
            Недавние
          </h2>
          {history.length > 0 && (
            <button
              type="button"
              className="danger compact-button"
              onClick={(event) => {
                returnFocus.current = event.currentTarget
                setConfirmDelete(null)
                setConfirmClear(true)
              }}
            >
              Очистить историю
            </button>
          )}
        </div>
        {historyLoading && <p role="status">Загрузка истории…</p>}
        {historyError && <p role="alert">Не удалось загрузить историю.</p>}
        {historyActionError === 'delete' && <p role="alert">Не удалось удалить запись истории. Повторите попытку.</p>}
        {historyActionError === 'clear' && <p role="alert">Не удалось очистить историю. Повторите попытку.</p>}
        {!historyLoading && !historyError && history.length === 0 && <p className="muted">История открытий пока пуста.</p>}
        {history.length > 0 && (
          <div className="catalog-list" role="list">
            {history.map((item) => (
              <div className="history-entry" key={item.production_id}>
                <CatalogRow
                  item={item}
                  favoritePending={pendingFavorites.has(item.production_id)}
                  onToggleFavorite={onToggleFavorite}
                />
                <button
                  type="button"
                  className="compact-button history-delete"
                  aria-label={`Удалить из истории: ${item.title}`}
                  onClick={(event) => {
                    returnFocus.current = event.currentTarget
                    setConfirmClear(false)
                    setConfirmDelete(item.production_id)
                  }}
                >
                  <span aria-hidden="true">Удалить</span>
                </button>
                {confirmDelete === item.production_id && (
                  <HistoryConfirmation
                    question={`Удалить «${item.title}» из истории?`}
                    confirmLabel="Подтвердить удаление"
                    returnFocus={returnFocus}
                    onCancel={() => setConfirmDelete(null)}
                    onConfirm={() => {
                      setConfirmDelete(null)
                      onDeleteHistory(item.production_id)
                    }}
                  />
                )}
              </div>
            ))}
          </div>
        )}
        {confirmClear && (
          <HistoryConfirmation
            question="Очистить всю историю открытий?"
            confirmLabel="Подтвердить очистку"
            returnFocus={returnFocus}
            onCancel={() => setConfirmClear(false)}
            onConfirm={() => {
              setConfirmClear(false)
              onClearHistory()
            }}
          />
        )}
        {historyAppendError && <p role="alert">Не удалось загрузить ещё историю.</p>}
        {historyNextCursor && !historyLoading && (
          <button type="button" className="load-more" disabled={historyAppendPending} onClick={onLoadMoreHistory}>
            {historyAppendPending ? 'Загрузка…' : 'Показать ещё историю'}
          </button>
        )}
      </section>

      <section className="library-section" aria-labelledby="favorites-title">
        <h2 id="favorites-title">Избранное</h2>
        {favoritesLoading && <p role="status">Загрузка избранного…</p>}
        {favoritesError && <p role="alert">Не удалось загрузить избранное.</p>}
        {!favoritesLoading && !favoritesError && favorites.length === 0 && <p className="muted">Добавьте песни в избранное.</p>}
        {favorites.length > 0 && (
          <div className="catalog-list" role="list">
            {favorites.map((item) => (
              <CatalogRow
                key={item.production_id}
                item={item}
                favoritePending={pendingFavorites.has(item.production_id)}
                onToggleFavorite={onToggleFavorite}
              />
            ))}
          </div>
        )}
        {favoritesAppendError && <p role="alert">Не удалось загрузить ещё избранное.</p>}
        {favoritesNextCursor && !favoritesLoading && (
          <button type="button" className="load-more" disabled={favoritesAppendPending} onClick={onLoadMoreFavorites}>
            {favoritesAppendPending ? 'Загрузка…' : 'Показать ещё избранное'}
          </button>
        )}
      </section>
    </div>
  )
}
