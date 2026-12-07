import { useState } from 'react'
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
  pendingFavorites: Set<string>
  onToggleFavorite: (item: CatalogItem) => void
  onDeleteHistory: (productionID: string) => void
  onClearHistory: () => void
}

export function LibrarySections({
  favorites,
  history,
  favoritesLoading,
  historyLoading,
  favoritesError,
  historyError,
  pendingFavorites,
  onToggleFavorite,
  onDeleteHistory,
  onClearHistory,
}: Props) {
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null)
  const [confirmClear, setConfirmClear] = useState(false)

  return (
    <div className="library-sections">
      <section className="library-section" aria-labelledby="recent-title">
        <div className="library-section-header">
          <h2 id="recent-title">Недавние</h2>
          {history.length > 0 && (
            <button
              type="button"
              className="danger compact-button"
              onClick={() => {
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
                  onClick={() => {
                    setConfirmClear(false)
                    setConfirmDelete(item.production_id)
                  }}
                >
                  <span aria-hidden="true">Удалить</span>
                </button>
                {confirmDelete === item.production_id && (
                  <div className="confirm catalog-confirm">
                    <p>Удалить «{item.title}» из истории?</p>
                    <button
                      type="button"
                      className="danger"
                      onClick={() => {
                        setConfirmDelete(null)
                        onDeleteHistory(item.production_id)
                      }}
                    >
                      Подтвердить удаление
                    </button>
                    <button type="button" onClick={() => setConfirmDelete(null)}>
                      Отмена
                    </button>
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
        {confirmClear && (
          <div className="confirm catalog-confirm">
            <p>Очистить всю историю открытий?</p>
            <button
              type="button"
              className="danger"
              onClick={() => {
                setConfirmClear(false)
                onClearHistory()
              }}
            >
              Подтвердить очистку
            </button>
            <button type="button" onClick={() => setConfirmClear(false)}>
              Отмена
            </button>
          </div>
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
      </section>
    </div>
  )
}
