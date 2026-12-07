import { Link } from 'react-router-dom'
import { accompanimentLabels } from '../accompaniment'
import type { CatalogItem } from '../api/catalog'
import { formatDuration } from '../format'

const languageLabels = { ru: 'Русский', en: 'English' } as const

type Props = {
  item: CatalogItem
  favoritePending: boolean
  onToggleFavorite: (item: CatalogItem) => void
}

export function CatalogRow({ item, favoritePending, onToggleFavorite }: Props) {
  return (
    <article className="catalog-row" role="listitem">
      <div className="catalog-row-main">
        <h3>
          <Link to={`/catalog/${encodeURIComponent(item.production_id)}`}>{item.title}</Link>
        </h3>
        <p className="catalog-artist">{item.artist}</p>
      </div>
      <div className="catalog-row-meta" aria-label="Метаданные">
        <span className="badge">{languageLabels[item.language]}</span>
        <span className="badge">{accompanimentLabels[item.accompaniment_mode]}</span>
        <span className="catalog-duration">{formatDuration(item.duration_ms)}</span>
      </div>
      <button
        type="button"
        className={item.is_favorite ? 'favorite-button is-favorite' : 'favorite-button'}
        aria-label={`Избранное: ${item.title}`}
        aria-pressed={item.is_favorite}
        title={item.is_favorite ? 'Удалить из избранного' : 'Добавить в избранное'}
        disabled={favoritePending}
        onClick={() => onToggleFavorite(item)}
      >
        <span aria-hidden="true">{item.is_favorite ? '★' : '☆'}</span>
      </button>
    </article>
  )
}
