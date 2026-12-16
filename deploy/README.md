# Деплой Karaoke на стенд

Выкладка на сервер с доступом по SSH: без реестра образов, без CI, без git на
сервере. Нужны только ssh и docker на сервере. Устройство и команды повторяют
деплой [Debion](../../Debion/deploy): то же `deploy.conf`, те же скрипты и
обёртки `.cmd`, тот же каталог на сервере. Отличается то, что отличается в
самом Karaoke: два образа (API и воркер) и базовый образ воркера на ~6 ГБ.

Ручной запуск стека из исходников (`docker compose -f deploy/docker-compose.yml
up --build`, [docs/operations.md](../docs/operations.md)) продолжает работать:
эти скрипты его не заменяют, а дают выкладку с проверками и откатом.

## Как это работает

API, интерфейс и пакет релиза собираются **на машине разработчика**; пакет
(≈4 МиБ `.tar.xz`) уезжает одним ssh-потоком. На сервере из него собираются
тонкие образы — только `COPY` и проверки, без компиляции и без сети, — и
контейнеры пересоздаются на новых образах.

```text
машина разработчика                       сервер стенда
───────────────────                       ─────────────
go test, pytest, vitest
go build (linux/amd64)          ssh       /opt/karaoke/
npm ci && npm run build   ──────────────► ├── .env               ← правится руками
код воркера + контракты                   ├── docker-compose.yml ← правится руками
tar + xz, sha256                          ├── releases/<релиз>/  ← пакет + Dockerfile'ы
                                          ├── backups/           ← дампы базы
                                          ├── logs/              ← журналы выкладок
                                          └── releases/history   ← что когда активно
                                                  │
                                          docker build → karaoke-api:<релиз>, karaoke-worker:<релиз>
                                          compose up postgres minio, бакет, pg_dump
                                          tag → karaoke-api:current;    up api;    ждём healthy, проверки
                                          tag → karaoke-worker:current; up worker; ждём healthy
                                          любой отказ → откат на предыдущие образы
```

Деплой **только читает** `/opt/karaoke/.env` и `/opt/karaoke/docker-compose.yml`
и не трогает nginx.

### Базовые образы

Всё, что требует сети — `apk`, `apt`, PyPI, индекс CPU-колёс PyTorch, GitHub
(`mt3-infer`), — живёт в двух базовых образах на сервере:

| Образ | Из чего | Тег |
| --- | --- | --- |
| `karaoke-api-base:<хеш>` | [stand/api-base.Dockerfile](stand/api-base.Dockerfile): alpine, ca-certificates, curl | хеш Dockerfile |
| `karaoke-worker-base:<хеш>` | [stand/worker-base.Dockerfile](stand/worker-base.Dockerfile): python, ffmpeg, fluidsynth, все зависимости из `worker/uv.lock` | хеш Dockerfile, `pyproject.toml`, `uv.lock` |

Тег — хеш входов, а не номер версии, который надо не забыть поднять. Правка
`worker/uv.lock` даёт новый тег; `deploy.sh` видит, что такого образа на
сервере нет, и **сам собирает его перед выкладкой** (10–30 минут, нужен
интернет на сервере). Остальные выкладки идут минуту-две и в сеть не ходят.

Образ релиза воркера ([stand/worker.Dockerfile](stand/worker.Dockerfile))
кладёт код в `PYTHONPATH` поверх базы и при сборке повторяет проверки
`deploy/worker.Dockerfile`: импорт всех адаптеров, librosa на настоящем звуке,
`basic-pitch`, `demucs`, `fluidsynth`, `ffmpeg`. Не прошёл — переключения нет.

## Как запускать на Windows

Скрипты написаны на bash (на сервере всё равно bash). Рядом лежат обёртки
`.cmd`: они находят `bash.exe` из Git for Windows и передают ему аргументы.

```powershell
cd D:\Project\Karaoke
.\deploy\bootstrap.cmd
.\deploy\deploy.cmd --dry-run
.\deploy\deploy.cmd
.\deploy\rollback.cmd --list
.\deploy\rollback.cmd
```

Код возврата пробрасывается наружу (`$LASTEXITCODE`). Из Git Bash — те же
команды через `./deploy/*.sh`. В терминале VS Code можно выбрать профиль Git
Bash (`Ctrl+Shift+P` → «Terminal: Select Default Profile»).

**Что нужно установить:** Git for Windows (bash, ssh, tar, xz), Go, Node.js с
npm, [uv](https://docs.astral.sh/uv/) (для тестов воркера; без него они
пропускаются с предупреждением). Docker локально для выкладки не нужен. WSL не
требуется; если используется — запускать изнутри WSL целиком.

### Особенности Windows

* **Переводы строк.** [.gitattributes](../.gitattributes) фиксирует LF для
  `*.sh` и файлов, уезжающих на сервер, и CRLF для `*.cmd`. Файл `.sh` с CRLF не
  запустится. Проверить: `file deploy/*.sh` — без «with CRLF line terminators».
* **BOM.** `Set-Content -Encoding utf8` в Windows PowerShell добавляет BOM.
  `deploy.conf` это переживает, а `.env` на сервере — нет: правьте его на
  сервере или заливайте через `bootstrap.cmd` (он чистит CR).
* **Два ssh.** У Git for Windows ssh на OpenSSL 3, у Windows — на LibreSSL, и
  первый отвергает часть RSA-ключей («error in libcrypto»). Скрипты выбирают
  клиента, чей `ssh-keygen` открывает ваш ключ; принудительно — `SSH_BIN` в
  `deploy.conf`. Проще всего — ключ ed25519: его принимают оба.
* **Подмена путей MSYS.** Не выставляйте `MSYS_NO_PATHCONV=1`: go.exe перестанет
  понимать пути `/tmp/...` и сложит бинарник мимо каталога сборки.

## Разовая настройка

### 1. На сервере: пользователь и docker

```bash
sudo adduser --disabled-password --gecos '' deploy
sudo usermod -aG docker deploy          # членство в группе docker = права root
sudo install -d -o deploy -g deploy -m 0750 /opt/karaoke
sudo systemctl enable docker
sudo -u deploy mkdir -p /home/deploy/.ssh
sudo -u deploy tee -a /home/deploy/.ssh/authorized_keys < ~/.ssh/id_ed25519.pub
```

Нужны `docker` с плагином `docker compose` v2, `flock` (`util-linux`), `xz`,
`tar`, `gzip`. Сервер — x86_64: образ воркера (PyTorch CPU, TensorFlow для Basic
Pitch) под arm64 не собирается. Память — не меньше 8 ГБ (Demucs и Whisper),
диск — от 30 ГБ (образ воркера ~6 ГБ, модели, медиа в MinIO).

### 2. Локально: настройки деплоя

```powershell
Copy-Item deploy\deploy.conf.example deploy\deploy.conf
# заполнить SSH_HOST, SSH_USER, SSH_KEY
```

`deploy.conf` в git не попадает.

### 3. Развернуть структуру на сервере

```powershell
.\deploy\bootstrap.cmd
```

Проверит сервер и порты, создаст каталоги, положит `docker-compose.yml` и
скелет `.env` (существующие **никогда** не перезаписываются), скачает образы
postgres и MinIO и соберёт оба базовых образа — сборка базы воркера идёт 10–30
минут.

### 4. Заполнить .env на сервере

```bash
ssh deploy@<сервер>
nano /opt/karaoke/.env
```

Секреты: `openssl rand -hex 32` (в Git Bash — `openssl rand -hex 32 | tr -d '\r\n'`).
Значение с `$` — в одинарных кавычках. Деплой откажется выкладывать, пока не
выполнено всё из таблицы:

| Переменная | Почему проверяется |
| --- | --- |
| нигде нет `ЗАМЕНИТЕ` и символов CR | незаполненный шаблон; CR попадает в пароли postgres и MinIO, и API к ним не подключится |
| нет `$` вне одинарных кавычек | compose подставит вместо `$x` переменную, и пароль молча станет другим |
| `KARAOKE_DB_PASSWORD` | задан и не `karaoke` из разработки |
| `KARAOKE_S3_SECRET_KEY` | не короче 8 символов (иначе MinIO не стартует) и не пароль разработки |
| `KARAOKE_WORKER_TOKEN` | не короче 32 символов и не опубликованное значение: с ним кто угодно забирает задачи воркера |
| `KARAOKE_S3_PUBLIC_ENDPOINT`, `KARAOKE_CORS_ORIGINS` | не localhost: браузер загружает исходники и медиа напрямую из MinIO по этим адресам |
| `KARAOKE_SECURE_COOKIES` | не `false`, если интерфейс на https |
| `KARAOKE_TRUSTED_PROXIES` | ровно `<KARAOKE_NETWORK_GATEWAY>/32`, и сеть стенда, если уже есть, создана с этим шлюзом: иначе API видит всех клиентов одним адресом, и один скрипт исчерпывает ограничители входа на всех |
| `KARAOKE_ADMIN_PASSWORD` | не короче 12 символов, если задан `KARAOKE_ADMIN_EMAIL` |

Подсеть `KARAOKE_NETWORK_SUBNET` (по умолчанию `172.30.0.0/24`) не должна
пересекаться с другими сетями docker, VPN и LAN на сервере. Порты на
`127.0.0.1` — `8096` (API), `8097` (S3), `8098` (консоль MinIO): разведены с
ProdFlow (8090), VideoWall (8092) и Debion (8094).

### 5. Подключить nginx

Нужны **два** имени: интерфейс и S3 — браузер ходит в MinIO напрямую по
подписанным ссылкам (так же устроен [Caddyfile.example](Caddyfile.example)).

```bash
sudo cp deploy/nginx/karaoke.conf /etc/nginx/sites-available/karaoke
# заменить karaoke.example.com, s3.karaoke.example.com и пути к сертификатам
sudo ln -s /etc/nginx/sites-available/karaoke /etc/nginx/sites-enabled/
sudo nginx -t && sudo systemctl reload nginx
```

Конфигурация закрывает снаружи `/internal/*` (маршруты воркера) и `/minio/*`,
перезаписывает `X-Forwarded-For` адресом клиента, пропускает загрузки до 2 ГиБ
потоком и передаёт MinIO заголовок `Host` без изменений (он входит в подпись).

## Ежедневный цикл

```powershell
.\deploy\deploy.cmd                  # тесты, сборка, выкладка
.\deploy\deploy.cmd --skip-tests     # без тестов
.\deploy\deploy.cmd --skip-backup    # без дампа базы
.\deploy\deploy.cmd --dry-run        # собрать пакет в корень репозитория, сервер не трогать
.\deploy\rollback.cmd --list         # релизы и дампы на стенде
.\deploy\rollback.cmd                # на предыдущий релиз
.\deploy\rollback.cmd <релиз>        # на конкретный релиз
.\deploy\bootstrap.cmd --base-only   # собрать недостающие базовые образы
.\deploy\bootstrap.cmd --rebuild-base  # пересобрать базовые (свежие пакеты ОС)
```

Что делает `deploy.sh` по шагам:

1. **Проверяет сервер до сборки**: инструменты, x86_64, compose стенда
   поднимает `karaoke-api:current` и `karaoke-worker:current`, в `.env` нет CR и
   `ЗАМЕНИТЕ`, свободно ≥ 4 ГиБ (≥ 16 ГиБ, если нужна сборка базы воркера).
2. **Тесты на этой машине**: `go test ./...`, `pytest -m "not slow"` воркера,
   `vitest` интерфейса. Интеграционные тесты Go с базой идут, только если задан
   `KARAOKE_TEST_DATABASE_URL` (иначе пропускают себя, о чём скрипт предупредит).
3. **Собирает** API под `linux/amd64`, интерфейс — в чистой копии `web/` и
   `contracts/` с `npm ci` (локальные `node_modules` и `dist` не используются и
   не меняются) и с проверкой, что `web/src/editor/types.ts` совпадает с
   контрактами. Код воркера и контракты берутся как для коммита: отслеживаемые и
   новые неигнорируемые файлы. В пакет попадает `RELEASE` — коммит, признак
   незакоммиченных правок, время, автор, версии Go и Node, базовые образы.
4. **Собирает недостающие базовые образы** на сервере (см. выше).
5. **Передаёт** пакет с проверкой sha256.
6. **На сервере под `flock`** (`release.sh`): проверяет `.env`; собирает образы
   релиза и проверяет их; поднимает postgres и MinIO и создаёт бакет; снимает
   дамп базы; предупреждает, если у воркера задача в работе; переключает API,
   ждёт `healthy` (миграции goose идут до запуска слушателя) и проверяет
   контуры; переключает воркер и ждёт `healthy`.
7. **При любом отказе** возвращает предыдущие образы, сохраняет журналы упавшего
   релиза и завершается ошибкой.

Идентификатор релиза: `20261216-053807-8d42131d5852-dirty` — время UTC, коммит,
`-dirty` при незакоммиченных правках.

### Что считается «выложилось»

| Проверка | Что ловит |
| --- | --- |
| `api` healthy (`/healthz`), без крах-петли | процесс поднялся, миграции применены, база и бакет доступны |
| `/v1/auth/me` без сессии → 401 | маршруты пользователей смонтированы |
| `POST /internal/v1/jobs/claim` без токена → 401 | маршруты воркера смонтированы и закрыты |
| `/` содержит `<title>Karaoke`, первый `/assets/*.js` отдаётся как JavaScript | интерфейс собран и цел: без скрипта браузер показал бы пустой экран при healthy сервере |
| `worker` healthy, без крах-петли | воркер запустился на новом коде и достаёт до API |

## Что нужно знать про откат

* **Схема базы назад не откатывается.** Миграции goose идут только вперёд;
  откат возвращает код. Если новая версия изменила схему, старый код на ней
  может не работать — тогда нужен дамп: `.\deploy\rollback.cmd --list` покажет
  список и точные команды. Дамп снимается перед каждым переключением в
  `backups/<релиз>.sql.gz`.
* **Бакет MinIO в дамп не входит** (медиа — гигабайты). Пакеты ссылаются на
  объекты по ключу и хешу, поэтому восстановление базы из старого дампа
  оставит в бакете лишние объекты, но не сломает существующие. Полное
  резервное копирование базы и бакета вместе — в
  [docs/operations.md](../docs/operations.md), «Backup and restore».
* **Пересоздание воркера прерывает текущую задачу.** SIGTERM даёт доработать
  шагу (до 60 с), остаток задачи подхватывается после истечения аренды. Деплой
  предупреждает, если задача в работе.

## Устройство каталога на сервере

| Путь | Что это | Кто меняет |
| --- | --- | --- |
| `.env` | секреты и настройки стенда | человек |
| `docker-compose.yml` | состав стенда (из [docker-compose.stand.yml](docker-compose.stand.yml)) | человек |
| `releases/<релиз>/` | распакованный пакет релиза | деплой |
| `releases/history` | какие релизы были активны, последний — текущий | деплой |
| `backups/*.sql.gz` | дампы базы перед переключением | деплой |
| `logs/*.log` | журналы сборок, выкладок, упавших релизов | деплой |
| `incoming/` | пакеты и контексты базовых образов в процессе передачи | деплой |

Тома docker: `karaoke_postgres-data`, `karaoke_minio-data`,
`karaoke_model-cache` (веса моделей; первая задача каждой модели скачивает их,
нужен интернет). **Не меняйте `name:` в compose стенда и имена томов** —
postgres и MinIO поднимутся на новых пустых томах.

## Если что-то пошло не так

| Сообщение | Что делать |
| --- | --- |
| `в .env есть символы CR` | `sed -i 's/\r$//' /opt/karaoke/.env` |
| `значение с $ без одинарных кавычек` | взять значение в `'…'` |
| `KARAOKE_TRUSTED_PROXIES должен быть ровно …/32` | привести к шлюзу из `KARAOKE_NETWORK_GATEWAY` |
| `сеть karaoke_default уже создана со шлюзом …` | вернуть прежние `KARAOKE_NETWORK_*` или `docker compose down` **без** `-v` и выложить заново |
| `ни один сервис не поднимается из karaoke-…:current` | в compose стенда у `api`/`worker` должно быть `image: karaoke-…:current` и `pull_policy: never`, без `build:` |
| `нет базового образа …` | `.\deploy\bootstrap.cmd --base-only` |
| `сборка базового образа не удалась` | хвост журнала в выводе, полностью — `logs/base-<api\|worker>.log`; обычно сеть сервера |
| `образ воркера не собрался или не прошёл проверку импорта` | `logs/<релиз>.build.log`; если там `Illegal instruction` — см. «Процессор без AVX» ниже |
| `… перезапускается по кругу` / `не стал healthy` | откат уже выполнен; журналы — `logs/<релиз>.failed.log` |
| `откат … тоже не удался` | `cd /opt/karaoke && docker compose ps && docker compose logs api worker` |
| `не удалось снять дамп базы` | `logs/<релиз>.pg_dump.log`; без дампа — `--skip-backup` |
| `идёт другой деплой или откат больше 10 минут` | дождаться; `logs/` |
| `Load key …: error in libcrypto` | `SSH_BIN=/c/Windows/System32/OpenSSH/ssh.exe` в `deploy.conf` или ключ ed25519 |

### Процессор без AVX

Виртуальные машины нередко получают от гипервизора урезанную модель процессора
(`QEMU Virtual CPU version 2.5+`, `kvm64`, `Common KVM processor`) без AVX и
AVX2, даже если физический процессор их умеет. Проверить:

```bash
grep -m1 'model name' /proc/cpuinfo; grep -ow -E 'avx|avx2|fma' /proc/cpuinfo | sort -u
```

Готовые колёса TensorFlow собраны с AVX, и на таком процессоре его импорт
убивает процесс (`Illegal instruction`, код 132). Поэтому базовый образ воркера
на стенде (`stand/worker-base.Dockerfile`) TensorFlow удаляет, и Basic Pitch
работает на ONNX-варианте той же модели (`nmp.onnx` через onnxruntime). Результат
совпадает с TensorFlow-вариантом с точностью до округлений. PyTorch, ONNX
Runtime и ctranslate2 сами выбирают доступные инструкции и работают и без AVX,
но заметно медленнее.

Если у вас есть доступ к настройкам виртуальной машины, лучше включить
процессору тип `host` (Proxmox: *Hardware → Processors → Type*; libvirt:
`<cpu mode='host-passthrough'/>`) или попросить об этом хостинг. Это ускорит
разделение на дорожки (demucs) и распознавание речи (whisper).

Полезные команды на сервере:

```bash
cd /opt/karaoke
docker compose ps                                        # состояние
docker compose logs -f api                               # журнал API
docker compose logs -f worker                            # журнал воркера
tail -5 releases/history                                 # последние релизы
docker compose exec api cat /app/RELEASE                 # что запущено
ss -ltnp | grep -E ':(8096|8097|8098)\b'                 # только 127.0.0.1
```

## Ограничения

* **Простой API — несколько секунд на выкладку**: контейнер пересоздаётся, nginx
  в это окно отвечает 502.
* **Один стенд на сервер**: теги `karaoke-*:current` общие.
* **Только amd64.**
* **Первая выкладка и каждая правка `worker/uv.lock` — долгие** (сборка базы
  воркера на сервере, нужен интернет).
* **Смена `KARAOKE_DB_PASSWORD` после первого запуска не применяется**: пароль
  фиксируется при инициализации тома. Менять через
  `docker compose exec postgres psql -U karaoke -c "ALTER USER karaoke PASSWORD '…'"`,
  затем `.env`.
