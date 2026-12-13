# Light theme and styled native controls

Status: approved 2026-12-13. Scope: web only.

## Native controls
- `input[type=file]::file-selector-button` styled like app buttons (surface, border, radius, height), with a gap before the file name. Browser text ("Файл не выбран") stays.
- Buttons and the file selector button get a subtle hover state.
- Checkboxes, radios and ranges use `accent-color: var(--accent)`.

## Light theme
- Dark tokens stay the default. Light tokens apply through `@media (prefers-color-scheme: light)` on `:root:not([data-theme='dark'])` and through `:root[data-theme='light']`. `color-scheme` follows. The error banner background becomes a token (`--danger-bg`).
- Light palette: near-white violet-tinted background, white surfaces, dark text, the same amber accent; darker link, danger, ok and focus colours meeting WCAG AA.
- Theme switch "Тема: Авто / Светлая / Тёмная" (a select) in the top bar next to "Выйти" and under the login and password-change forms. The choice is stored in `localStorage` (`karaoke.theme`); unreadable storage means auto. Auto follows the OS live.
- A tiny inline script in `index.html` sets `data-theme` before first paint (no CSP on the stand).
- Stay dark in both themes: the player video with captions and the editor piano roll (canvas). Controls around them follow the theme.
- New `web/src/theme.ts` and `ThemeSwitch` component; edits in `styles.css`, `index.html`, `App.tsx`, `LoginPage.tsx`, `PasswordChangePage.tsx`.

## Testing
- `theme.ts`: read/write, storage errors, default auto, apply sets/removes `data-theme`.
- `ThemeSwitch`: changing the value applies and stores the theme.
- Screenshots of main pages in both themes.
