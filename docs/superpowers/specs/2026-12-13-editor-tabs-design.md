# Editor tabs: Оформление, Текст, Музыка

Status: approved 2026-12-13. Scope: web editor only.

- Order on the page: header (back link, title, revision, save state, save errors), then the shared «Предпросмотр», then a tab list [Оформление] [Текст] [Музыка].
- Оформление: visualizer settings (cover, background search, colours) and production metadata.
- Текст: reference lyrics, lyrics timeline, lyrics editor.
- Музыка: tracks, note toolbar, piano roll, note inspector, tempo; the narrow-screen and empty-score notices live here.
- «Оформление» is selected on every load; the choice is not stored or put in the URL.
- WAI-ARIA tabs: `tablist`/`tab`/`tabpanel`, `aria-selected`, `aria-controls`/`aria-labelledby`, roving tabindex, ←/→ (wrapping), Home/End move and activate.
- Inactive panels stay mounted and are `hidden`, so selections, an upload or a search in progress survive switching. The piano roll must draw correctly when its panel is shown.
- Tests: tab behaviour and keyboard; existing editor tests switch tabs before reaching hidden content.
