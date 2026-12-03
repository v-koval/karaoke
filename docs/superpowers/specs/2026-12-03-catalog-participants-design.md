# Дизайн каталога и участников

> **Статус:** дизайн согласован пользователем по четырём разделам 2026-12-03. Подпроект расширяет текущий Karaoke modular monolith для одной площадки с доступом из Интернета; multi-tenancy и внешние сервисы не вводятся.

## 1. Цель и контекст

Karaoke уже содержит staff authentication, редактор постановок, immutable revisions, опубликованные package v1/v2 и player с `final.mp4` и `words.json`. Сейчас каталог и пакеты доступны только ролям `admin` и `editor`.

Подпроект добавляет самостоятельную регистрацию участников, общий каталог всех опубликованных постановок площадки, воспроизведение последнего пакета, избранное, историю открытий и администрирование participant-аккаунтов. Существующие staff workflows и package formats сохраняются.

## 2. Принятые продуктовые решения

- Добавляется роль `participant`; роли `admin` и `editor` не меняются.
- Регистрация требует только email и пароль. Аккаунт активируется сразу, без SMTP и подтверждения email.
- В participant UI используется часть email до `@`; display name и avatar отсутствуют.
- Каталог и player не являются anonymous: требуется активный аккаунт любой роли. Participant не получает staff capabilities.
- Participant видит все постановки площадки, для которых опубликован хотя бы один пакет, но только последний пакет каждой постановки.
- Staff сохраняет доступ ко всем immutable package versions и прежнему рабочему процессу.
- Избранное и история ссылаются на production и после новой публикации ведут на последний пакет.
- История хранит только последнее открытие и его время, без playback position, процента просмотра и статистики.
- Воспроизведение всегда начинается с начала. Повторное открытие обновляет `last_opened_at`.
- Participant может удалить отдельную history entry или очистить всю свою историю.
- Администратор может отключить/включить participant и задать временный пароль. Старый пароль администратору не показывается.
- Блокировка сохраняет избранное и историю.
- ZIP download остаётся staff-only.
- Доступ рассчитан на одну площадку в Интернете, а не только на LAN.

## 3. Не входит в объём

- Multi-tenancy, несколько площадок и разграничение каталога между ними.
- Anonymous catalog, публичные ссылки и неавторизованное воспроизведение.
- SMTP, email confirmation и self-service password reset по email.
- Display name, avatar и расширенный профиль.
- Playback resume, журнал каждого seek/play event и статистика просмотра.
- Вечеринки, очереди, рейтинги, комментарии, социальные функции и микрофон.
- Participant ZIP download, доступ к исходникам, working stems, manifest, revisions и SoundFont.
- Переключатель accompaniment внутри player: пакет по-прежнему содержит одну фонограмму.
- Изменения Python worker, recognition/separation models и pipeline stages.
- Внешние CAPTCHA, AI API, breach-password services и передача email или медиа внешним сервисам.

## 4. UX и пользовательские сценарии

### 4.1. Регистрация и вход

1. Participant открывает форму регистрации, вводит email и пароль.
2. Frontend получает self-hosted proof-of-work challenge и вычисляет решение в Web Worker, не блокируя основной UI thread.
3. После успешной регистрации backend создаёт активную сессию и открывает каталог.
4. Ошибки полей показываются у соответствующих полей. Наличие аккаунта и внутренние причины отказа не раскрываются.
5. Если администратор задал временный пароль, после входа доступны только обязательная смена пароля, `me` и logout. Каталог и остальные API блокируются до смены.

### 4.2. Гибридный каталог

Выбран вариант C:

- сверху — «Недавно открыто» и «Избранное»;
- ниже — компактный общий список;
- поиск по названию и исполнителю;
- фильтры по языку и accompaniment mode;
- сортировка по новизне, названию и исполнителю;
- кнопка избранного в строке постановки;
- адаптивная раскладка: на телефоне сначала действия и подборки, затем список во всю ширину.

Пустые подборки скрываются с понятной подсказкой, а не отображаются как ошибка. Ошибка загрузки общего каталога не заменяется пустым состоянием: показывается сообщение и retry.

### 4.3. Player и история

Participant открывает постановку по стабильному production URL. Frontend независимо запрашивает player descriptor и обновляет историю. Ошибка history API не мешает воспроизведению и показывает ненавязчивое предупреждение.

Player использует существующие `final.mp4` и `words.json`, captions/word highlighting и metadata v1/v2. ZIP, SoundFont, separation provenance и staff actions не отображаются.

Participant может очистить одну запись или всю историю после подтверждения. Это не удаляет избранное и не влияет на пакеты.

### 4.4. Администрирование

Admin получает список participant-аккаунтов с email, active status и техническими датами. Доступны disable/enable и password reset. Reset возвращает временный пароль один раз для передачи участнику; последующий просмотр этого пароля невозможен.

Личные избранное и история участников через admin/staff routes не выдаются. Editor не получает account administration capabilities.

## 5. Архитектура модулей

Расширяются текущие Go backend и React frontend без отдельного BFF или microservices:

- `identity` — participant registration, password change/reset и account administration;
- `catalog` — latest-package projection, search/filter/sort, pagination и participant player descriptor;
- `library` — собственные favorites/history текущего пользователя;
- `auth` — существующие sessions, cookies, CSRF, role checks и password hashing;
- `packages` — существующая проверка immutable package assets и short-lived public signed GET URLs;
- `httpapi` — единая маршрутизация и middleware.

Participant authorization добавляется отдельными read/library routes. Participant не добавляется в `RequireEditor`, а staff handlers не ослабляются. Python worker и pipeline не меняются.

## 6. Модель данных

### 6.1. Users и challenges

- В PostgreSQL enum `user_role` добавляется `participant`.
- В `users` добавляется `must_change_password boolean NOT NULL DEFAULT false`.
- Существующие `users.active`, case-insensitive unique email, sessions и Argon2id hashes переиспользуются.
- `registration_challenges` содержит случайный `id`, `challenge_hash`, `difficulty`, `expires_at`, `consumed_at` и `created_at`. Исходный challenge хранится только в виде SHA-256 hash.
- Истёкшие и давно погашенные challenges удаляются ограниченной фоновой очисткой; очистка не затрагивает пользовательские данные.

### 6.2. Favorites и history

`favorites`:

- `user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE`;
- `production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE`;
- `created_at timestamptz NOT NULL DEFAULT now()`;
- primary key `(user_id, production_id)`;
- индекс `(user_id, created_at DESC, production_id)`.

`history`:

- `user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE`;
- `production_id uuid NOT NULL REFERENCES productions(id) ON DELETE CASCADE`;
- `last_opened_at timestamptz NOT NULL`;
- primary key `(user_id, production_id)`;
- индекс `(user_id, last_opened_at DESC, production_id)`.

Повторное открытие — один atomic UPSERT, обновляющий `last_opened_at`. Отдельная строка на каждое открытие не создаётся.

Добавляются latest-package index по `(production_id, created_at DESC, id DESC)` и `pg_trgm` GIN indexes по `lower(productions.title)` и `lower(productions.artist)`.

## 7. Catalog query и pagination

Latest-package projection выбирает один package на production по `created_at DESC, id DESC`. Неопубликованные productions исключаются. Publication остаётся атомарной: package row и assets становятся видимыми только после всех существующих проверок.

Поиск — case-insensitive substring match по title/artist с экранированием пользовательских `%`, `_` и escape character. Поддерживаются значения language `ru`, `en` и accompaniment mode `synth`, `demucs_no_vocals`.

Сортировки:

- `newest`: package `created_at DESC`, затем `production_id DESC`;
- `title`: `lower(title) ASC`, затем `production_id ASC`;
- `artist`: `lower(artist) ASC`, `lower(title) ASC`, затем `production_id ASC`.

Используется keyset cursor pagination, 24 элемента по умолчанию, максимум 100. Cursor содержит последние sort values, production ID и fingerprint запроса; cursor от другого набора filters/sort отклоняется. Это предотвращает дубли и пропуски при новых публикациях. Cursor не является authorization boundary.

«Новизна» означает время публикации последнего пакета. Избранное и history применяют те же безопасные catalog item fields, но сортировка избранного — по `favorites.created_at DESC`, истории — по `last_opened_at DESC`.

## 8. HTTP API и ответы

Все routes используют существующий `/v1` prefix. JSON field names — snake_case.

### 8.1. Identity

| Метод и route | Доступ | Назначение |
| --- | --- | --- |
| `POST /v1/auth/register/challenge` | anonymous | Выдать registration PoW challenge |
| `POST /v1/auth/register` | anonymous | Создать participant и сессию |
| `POST /v1/auth/password/change` | authenticated | Сменить текущий/временный пароль |
| `GET /v1/admin/participants` | admin | Список participant-аккаунтов |
| `PATCH /v1/admin/participants/{id}` | admin | Изменить только `active` |
| `POST /v1/admin/participants/{id}/password-reset` | admin | Задать одноразово показываемый временный пароль |

Registration request содержит `email`, `password`, `challenge_id`, `challenge`, `nonce`. Успешный response имеет тот же безопасный user shape, что `me`: `id`, `email`, `role`, `must_change_password`; session cookie устанавливается сервером.

Password change получает `current_password`, `new_password`; reset получает `new_temporary_password`. Password change снимает `must_change_password` и отзывает остальные сессии, оставляя только новую текущую сессию. Reset и disable отзывают все сессии аккаунта.

### 8.2. Catalog и library

| Метод и route | Доступ | Назначение |
| --- | --- | --- |
| `GET /v1/catalog` | active user | Поиск, filters, sort и cursor |
| `GET /v1/catalog/{productionID}/player` | active user | Descriptor последнего package и два signed GET |
| `GET /v1/favorites` | active user | Собственное избранное |
| `PUT /v1/favorites/{productionID}` | active user | Идемпотентно добавить в избранное |
| `DELETE /v1/favorites/{productionID}` | active user | Идемпотентно удалить из избранного |
| `GET /v1/history` | active user | Собственная история |
| `POST /v1/history/{productionID}` | active user | Atomic UPSERT последнего открытия |
| `DELETE /v1/history/{productionID}` | active user | Удалить одну запись |
| `DELETE /v1/history` | active user | Очистить всю свою историю |

`CatalogItem` содержит только `production_id`, `title`, `artist`, `language`, `duration_ms`, `accompaniment_mode`, `published_at` и `is_favorite`. List response: `items`, `next_cursor`.

`PlayerDescriptor` содержит `production_id`, `package_id`, `title`, `artist`, `language`, `duration_ms`, `accompaniment_mode`, `video` и `words`. Последние два — `{url, expires_at}` на `video/final.mp4` и `lyrics/words.json` соответственно. Revision, storage keys, manifest, SoundFont и separation details отсутствуют.

History UPSERT возвращает `production_id`, `last_opened_at`. DELETE одной несуществующей записи успешен с точки зрения владельца и не раскрывает чужие данные.

## 9. Package access и смена версии

Participant player route заново разрешает последний package по production и вызывает отдельный participant-limited signing method. Method принимает только server-resolved package и два exact paths: `video/final.mp4`, `lyrics/words.json`. Browser-supplied storage keys и arbitrary package IDs не принимаются.

Signed URLs используют существующий public S3 endpoint и короткий TTL. Они естественно закрепляют package только для текущего playback session: новая публикация не обрывает уже начатое видео и не смешивает range requests разных package versions. При следующем открытии production player route выдаёт URLs последнего package.

Стабильные catalog/favorites/history/production URLs версию не закрепляют. Short-lived media URL нельзя использовать как durable ссылку на старую версию или для выбора произвольной версии.

Staff package/file/download routes сохраняют текущую авторизацию. Наличие participant session не открывает ZIP, manifest, accompaniment stems, source, revisions или любые working objects.

## 10. Registration proof-of-work и rate limiting

### 10.1. Challenge protocol

- Backend генерирует криптографически случайный challenge минимум 128 бит и UUID challenge ID. В JSON challenge передаётся как lowercase hex.
- Response содержит `challenge_id`, `challenge`, `difficulty`, `expires_at`; TTL — 5 минут.
- `nonce` — строка с unsigned decimal integer без leading zeros, кроме значения `"0"`. Browser вычисляет `SHA-256(UTF8(challenge || ":" || nonce))` в Web Worker через `hash-wasm`, зафиксированную lockfile и включённую в локальный frontend bundle.
- Default difficulty — 20 начальных нулевых бит; допустимый configured range — 18–24.
- Backend проверяет `SHA-256(decoded challenge bytes) = challenge_hash`, затем повторно вычисляет solution hash, проверяет difficulty, срок и single use через atomic conditional update.
- Каждый registration attempt с валидным решением погашает challenge независимо от того, создан ли аккаунт. Повторное использование отклоняется.
- Challenge предназначен только для registration и не заменяет rate limiting или авторизацию.

### 10.2. Rate limits

Отдельные configurable limits применяются к challenge issue, registration, login, password change/reset и admin actions. Ключи включают client IP, а для login/registration дополнительно нормализованный email. Ответ — `429 rate_limited` и `Retry-After`.

IP определяется из socket, если запрос пришёл не от trusted proxy. `Forwarded`/`X-Forwarded-For` учитываются только для явно configured trusted proxy hops; spoofed header от остальных клиентов игнорируется.

Начальный production deployment использует один API replica с текущим process-local limiter. Перед горизонтальным scaling требуется shared rate-limit state; несколько replicas с независимыми counters не считаются эквивалентной защитой.

## 11. Пароли, блокировка и сессии

- Используется существующий Argon2id service и его bounded concurrency.
- Минимальная длина каждого нового participant/admin-reset пароля — 12 символов, максимальная — 128. Существующие staff hashes не меняются до следующей смены пароля.
- Admin задаёт временный пароль, не видя старый; `must_change_password=true`, все сессии participant удаляются.
- При `must_change_password=true` middleware разрешает только `me`, logout и password change. После смены прежние сессии отзываются.
- Disable удаляет все сессии и запрещает новый login. Favorites/history сохраняются. Enable не восстанавливает удалённые сессии.
- Admin не может отключить собственный аккаунт. В этом подпроекте admin routes не меняют роли; общий account service дополнительно не должен позволять снять роль последнего активного admin.
- Login с неверным, неизвестным или disabled credentials возвращает общий `invalid_credentials`, не раскрывая причину. Уже аутентифицированный запрос, обнаруживший disabled account до отзыва cookie, получает `403 account_disabled`.

## 12. Internet security и приватность

- HTTPS reverse proxy обязателен; HTTP перенаправляется на HTTPS, HSTS включён.
- HttpOnly, Secure, SameSite cookies, CSRF и server-side role checks сохраняются.
- PostgreSQL не публикуется наружу. Прямой MinIO port не публикуется: существующий S3 public endpoint доступен только через HTTPS reverse proxy, а signed capabilities остаются exact-object и short-lived.
- Production secrets и пароли БД передаются через environment/secret files вне git. Локальные demo credentials запрещены для production.
- Логи не содержат passwords, raw challenges/nonces, session/CSRF tokens, signed query strings и media contents.
- Admin видит только технические account fields, не favorites/history. Participant видит только собственные library rows.
- Email, песни, названия и reports не передаются внешним сервисам.

## 13. Ошибки и recovery

- Unknown production, production без package и чужой/недоступный resource: общий `404 not_found`.
- Participant обращается к staff route: `403 forbidden`; disabled account в установленной сессии: `403 account_disabled`.
- Invalid/expired/consumed challenge: `400 invalid_challenge`; UI получает новый challenge и позволяет повторить.
- Duplicate account или невозможность регистрации без validation error: общий `registration_unavailable`, без подтверждения существования email.
- Rate limit: `429 rate_limited` с `Retry-After`; PoW не даёт bypass.
- Временные DB/S3 failures: существующий sanitized 5xx contract; UI предлагает retry.
- Истёкший signed media URL: frontend заново запрашивает player descriptor по production и получает последний package. Уже проигрываемое видео не переключается автоматически.
- History write failure не блокирует player. Ошибка каталога не отображается как пустой каталог.
- Disable/reset revocation выполняется в одной DB transaction с изменением аккаунта. При transaction failure никакая часть операции не считается завершённой.

## 14. Миграция и deployment

### 14.1. Миграции

Migration 8 выполняет только `ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'participant'` через Goose `NO TRANSACTION`.

Migration 9 в обычной transaction добавляет `must_change_password`, registration challenges, favorites/history, `pg_trgm` и indexes. PostgreSQL role должен иметь право создать extension.

Сначала применяются migrations 8 и 9, затем обновляются API/frontend. Старый код продолжает работать с добавленными columns/tables; participant не может получить staff capabilities из-за одного лишь наличия enum value.

Production rollback приложения не требует удаления новых tables. SQL down предназначен только для пустой pre-production БД: он блокируется при наличии participant users; значение enum не удаляется. Favorites/history нельзя молча удалить ради rollback. Перед production migration обязателен проверенный backup.

### 14.2. Deployment

Сохраняются текущие Docker/Compose и единый React build. Добавляются настройки trusted proxies, PoW difficulty, rate limits и HTTPS proxy. Создаются новые production secrets и сильный admin password.

Healthcheck проверяет API/БД, но не раскрывает versions, configuration или user counts. Обновление local stand и production выполняется раздельно. Чужие сервисы и volumes не изменяются; обычный `down` выполняется без `-v`.

Operations documentation включает backup/rollback приложения, migration privileges, HTTPS/S3 public endpoint, trusted proxies, rate limits, первый admin account и production checklist.

## 15. Тестирование

### 15.1. Backend unit/integration

- Migration up и guarded down; старые staff users/sessions остаются рабочими.
- Registration validation, Argon2id, generic errors, PoW verification, expiry, difficulty и concurrent single use.
- Rate limits по IP/email, trusted proxy parsing и spoofed forwarded headers.
- Password change/reset, `must_change_password` route gate, disable/enable и session revocation.
- Role matrix: participant не получает staff API, ZIP, manifest, revisions, stems, SoundFont, source и storage keys.
- Latest package selection, исключение unpublished productions и отсутствие partial packages.
- Search case folding и `%`/`_` escaping, filters, все sorts, stable cursor и concurrent publication.
- Favorites idempotency, history UPSERT/delete/clear и строгая user isolation.
- Favorites/history/player переходят на новый package; ранее выданный signed URL не выбирает версии и истекает.
- Transaction rollback при disable/reset failure и отсутствие чувствительных logs.

### 15.2. Frontend

- Registration и Web Worker PoW, invalid/expired challenge retry и rate-limit состояние.
- Обязательная смена временного пароля и logout.
- Hybrid catalog, search/filter/sort/cursor, избранное, history delete/clear и ошибки/empty states.
- Player v1/v2, начало с начала, history failure без блокировки playback и refresh истёкшего media URL.
- Admin participant list, disable/enable и однократное отображение temporary password.
- Desktop/mobile browser flows и keyboard accessibility.

Существующие Go, worker и frontend suites запускаются регрессионно; frontend verification использует pinned Node 22. Catalog tests не требуют повторного AI recognition. Минимум один full-stack browser acceptance использует реально опубликованные package v1 и v2 и проверяет participant registration → catalog → playback → favorite/history → republish → latest version.

## 16. Критерии готовности

1. Participant может зарегистрироваться через HTTPS, найти постановку и воспроизвести её последний package.
2. Catalog, favorites и history после публикации ведут на последнюю версию; текущее воспроизведение не смешивает версии.
3. Participant управляет только своими favorites/history и не получает чужие или staff resources.
4. Disable и password reset немедленно отзывают доступ без потери личных данных; временный пароль требует смены.
5. Registration защищена self-hosted single-use PoW и rate limits без внешних сервисов.
6. Все существующие staff workflows, package v1/v2 и regression tests проходят.
7. Migration, backup/rollback, HTTPS/trusted-proxy configuration и production checklist задокументированы.
