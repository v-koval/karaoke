#!/usr/bin/env bash
# Серверная часть деплоя Karaoke. Едет внутри пакета релиза и запускается из
# его каталога, поэтому всегда соответствует выкладываемому коду.
#
# Что делает: проверяет .env, собирает образы релиза (API и воркер), поднимает
# postgres и MinIO, снимает дамп базы, переставляет теги karaoke-*:current,
# пересоздаёт сначала API, потом воркер, проверяет каждого и при неудаче
# возвращает предыдущие образы.
#
# Инварианты:
#   * .env и docker-compose.yml на сервере только читаются;
#   * активный релиз — последняя строка releases/history;
#   * неудачный выпуск не оставляет стенд без работающих контейнеров;
#   * ошибка уборки не превращает успешный деплой в неудачный;
#   * значения секретов не попадают ни в вывод, ни в журналы.
#
# Взаимное исключение двух деплоев обеспечивает вызывающий (deploy.sh) через
# flock на <REMOTE_ROOT>/.deploy.lock.

set -euo pipefail

RELEASE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RELEASE_ID="$(basename "$RELEASE_DIR")"
ROOT="$(cd "$RELEASE_DIR/../.." && pwd)"

HISTORY="$ROOT/releases/history"
BACKUP_DIR="$ROOT/backups"
LOG_DIR="$ROOT/logs"
KEEP_RELEASES="${KEEP_RELEASES:-5}"
KEEP_BACKUPS="${KEEP_BACKUPS:-10}"
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-180}"
SKIP_BACKUP="${SKIP_BACKUP:-0}"

say()  { printf '  %s\n' "$*"; }
fail() { printf 'ОШИБКА: %s\n' "$*" >&2; exit 1; }

compose() { docker compose --project-directory "$ROOT" -f "$ROOT/docker-compose.yml" "$@"; }

# container_of печатает идентификатор контейнера сервиса. Имя контейнера не
# задаётся строкой: в docker-compose.yml стенда его могли изменить.
container_of() { compose ps -q "$1" 2>/dev/null | head -n 1; }

# env_value печатает значение переменной из .env без окружающих кавычек.
# Вызывается только внутри подстановки в присваивание: значение остаётся в
# переменной оболочки и в вывод не попадает. cut -f2- — в секрете может быть «=».
env_value() {
    local v
    v="$(grep -m1 "^$1=" "$ROOT/.env" 2>/dev/null | cut -d= -f2- || true)"
    case "$v" in
        \'*\') v="${v#\'}"; v="${v%\'}" ;;
        \"*\") v="${v#\"}"; v="${v%\"}" ;;
    esac
    printf '%s' "$v"
}

PREVIOUS_ID=""
SWITCHED=""   # какие сервисы уже пересозданы на новом образе

# rollback_to_previous возвращает API и воркер на предыдущие образы и завершает
# деплой ошибкой. Журналы упавшего релиза сохраняются до пересоздания
# контейнеров: иначе улики исчезают вместе с ними.
rollback_to_previous() {
    local reason="$1" svc
    printf 'ОШИБКА: %s\n' "$reason" >&2
    {
        for svc in api worker; do
            echo "===== $svc"
            compose logs --no-color --tail 300 "$svc" 2>&1 || true
        done
    } > "$LOG_DIR/$RELEASE_ID.failed.log" 2>&1
    say "последние строки журналов:"
    tail -n 25 "$LOG_DIR/$RELEASE_ID.failed.log" 2>/dev/null | sed 's/^/    /' >&2 || true

    if [ -z "$PREVIOUS_ID" ] \
        || ! docker image inspect "karaoke-api:$PREVIOUS_ID" >/dev/null 2>&1 \
        || ! docker image inspect "karaoke-worker:$PREVIOUS_ID" >/dev/null 2>&1; then
        fail "предыдущих образов нет — стенд остался на неисправном релизе $RELEASE_ID (журнал: $LOG_DIR/$RELEASE_ID.failed.log)"
    fi
    say "откат на предыдущий релиз $PREVIOUS_ID"
    docker tag "karaoke-api:$PREVIOUS_ID" karaoke-api:current
    docker tag "karaoke-worker:$PREVIOUS_ID" karaoke-worker:current
    # Пересоздаются только те сервисы, которые успели переключиться: воркер,
    # не тронутый до отказа API, продолжает свою задачу.
    local ok=1
    for svc in api worker; do
        case " $SWITCHED " in *" $svc "*) ;; *) continue ;; esac
        compose up -d --no-deps --force-recreate "$svc" >>"$LOG_DIR/$RELEASE_ID.up.log" 2>&1 || ok=0
    done
    if [ "$ok" -eq 1 ] && wait_healthy api 120 >/dev/null 2>&1; then
        fail "релиз $RELEASE_ID не поднялся, выполнен откат на $PREVIOUS_ID (журнал: $LOG_DIR/$RELEASE_ID.failed.log)"
    fi
    fail "релиз $RELEASE_ID не поднялся, и откат на $PREVIOUS_ID тоже не удался — нужно ручное вмешательство (журналы: $LOG_DIR/$RELEASE_ID.*)"
}

# wait_healthy ждёт состояния healthy у сервиса $1 не дольше $2 секунд. При
# неудаче печатает причину и возвращает 1.
#
# Счётчик перезапусков — достаточный признак крах-петли: контейнер, падающий на
# разборе конфигурации или на миграции, между опросами успевает и запуститься,
# и умереть. Ложных срабатываний нет: контейнер пересоздан с --force-recreate,
# счётчик относится только к этому релизу.
wait_healthy() {
    local svc="$1" timeout="$2" deadline cid state restarts
    deadline=$(( $(date +%s) + timeout ))
    while :; do
        cid="$(container_of "$svc")"
        if [ -z "$cid" ]; then echo "контейнер $svc не создан"; return 1; fi
        state="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}нет-healthcheck{{end}}' "$cid" 2>/dev/null || echo отсутствует)"
        restarts="$(docker inspect --format '{{.RestartCount}}' "$cid" 2>/dev/null || echo 0)"
        [ "$state" = healthy ] && return 0
        if [ "$state" = нет-healthcheck ]; then
            echo "у контейнера $svc нет HEALTHCHECK — проверьте, не отключён ли healthcheck в docker-compose.yml"
            return 1
        fi
        if [ "${restarts:-0}" -gt 3 ]; then
            echo "$svc перезапускается по кругу (перезапусков: $restarts, состояние: $state)"
            return 1
        fi
        if [ "$(date +%s)" -ge "$deadline" ]; then
            echo "$svc не стал healthy за ${timeout} с (состояние: $state)"
            return 1
        fi
        sleep 3
    done
}

# check_image_in_use проверяет, что контейнер сервиса поднят именно на теге
# :current. Compose со своим build: или собственным тегом молча игнорирует
# karaoke-*:current — стенд остался бы на старом коде.
check_image_in_use() {
    local svc="$1" repo="$2" cid running want
    cid="$(container_of "$svc")"
    [ -n "$cid" ] || return 0
    running="$(docker inspect --format '{{.Image}}' "$cid" 2>/dev/null || true)"
    want="$(docker image inspect "$repo:current" --format '{{.Id}}' 2>/dev/null || true)"
    if [ -n "$running" ] && [ -n "$want" ] && [ "$running" != "$want" ]; then
        echo "контейнер $svc поднялся не на $repo:current — в $ROOT/docker-compose.yml у сервиса $svc свой образ или build:"
        return 1
    fi
}

# --- Проверки перед началом ---------------------------------------------------

[ -f "$ROOT/docker-compose.yml" ] || fail "нет $ROOT/docker-compose.yml — сначала разовая настройка (bootstrap.sh)"
[ -f "$ROOT/.env" ] || fail "нет $ROOT/.env — сначала разовая настройка (bootstrap.sh)"
mkdir -p "$BACKUP_DIR" "$LOG_DIR"
touch "$HISTORY"
umask 077

# CR в .env превращает значения в "…\r": postgres и MinIO такие пароли
# принимают как есть, а приложение потом не может войти. Форма с tr, а не
# grep $'\r': grep из Git Bash снимает CR при чтении, и проверка не сработала
# бы при локальной отладке скрипта.
if [ -n "$(LC_ALL=C tr -dc '\r' < "$ROOT/.env")" ]; then
    fail "в $ROOT/.env есть символы CR (файл сохранён с CRLF). Исправить: sed -i 's/\r\$//' $ROOT/.env"
fi
if grep -q 'ЗАМЕНИТЕ' "$ROOT/.env"; then
    fail "в $ROOT/.env остались незаполненные значения (ЗАМЕНИТЕ-…)"
fi
# Незаключённый в одинарные кавычки $ compose подставляет как переменную:
# пароль молча становится короче, и база инициализируется не тем, что в файле.
if grep -Eq "^[A-Za-z_][A-Za-z0-9_]*=[^'].*\\$" "$ROOT/.env"; then
    fail "в $ROOT/.env есть значение с \$ без одинарных кавычек — compose подставит вместо него переменную. Возьмите значение в '…'"
fi

v="$(env_value KARAOKE_DB_PASSWORD)"
[ -n "$v" ] || fail "в $ROOT/.env не задан KARAOKE_DB_PASSWORD"
[ "$v" != karaoke ] || fail "KARAOKE_DB_PASSWORD равен паролю для разработки"

v="$(env_value KARAOKE_S3_SECRET_KEY)"
[ "${#v}" -ge 8 ] || fail "KARAOKE_S3_SECRET_KEY короче 8 символов — MinIO с таким паролем не стартует"
[ "$v" != karaoke-local-only ] || fail "KARAOKE_S3_SECRET_KEY равен паролю для разработки"
[ -n "$(env_value KARAOKE_S3_ACCESS_KEY)" ] || fail "в $ROOT/.env не задан KARAOKE_S3_ACCESS_KEY"

v="$(env_value KARAOKE_WORKER_TOKEN)"
[ "${#v}" -ge 32 ] || fail "KARAOKE_WORKER_TOKEN короче 32 символов — API не запустится (config.Load)"
case "$v" in
    local-only-worker-token-0123456789abcdef|0123456789abcdef0123456789abcdef)
        fail "KARAOKE_WORKER_TOKEN равен опубликованному значению для разработки — с ним кто угодно забирает задачи воркера" ;;
esac

# Адреса, которые уходят в браузер. С localhost стенд выглядит рабочим с самого
# сервера и не работает ни у кого больше: загрузка и медиа идут по подписанным
# ссылкам на KARAOKE_S3_PUBLIC_ENDPOINT, а MinIO пускает только origin из
# KARAOKE_CORS_ORIGINS.
v="$(env_value KARAOKE_S3_PUBLIC_ENDPOINT)"
case "$v" in
    "")                      fail "в $ROOT/.env не задан KARAOKE_S3_PUBLIC_ENDPOINT" ;;
    *localhost*|*127.0.0.1*) fail "KARAOKE_S3_PUBLIC_ENDPOINT указывает на localhost — браузеры пользователей не загрузят ни исходники, ни медиа" ;;
    http://*|https://*)      : ;;
    *)                       fail "KARAOKE_S3_PUBLIC_ENDPOINT должен начинаться с http:// или https://" ;;
esac
cors="$(env_value KARAOKE_CORS_ORIGINS)"
case "$cors" in
    "")                      fail "в $ROOT/.env не задан KARAOKE_CORS_ORIGINS" ;;
    *localhost*|*127.0.0.1*) fail "KARAOKE_CORS_ORIGINS указывает на localhost — MinIO отвергнет запросы браузеров с адреса стенда" ;;
esac
case "$cors" in
    *https://*)
        [ "$(env_value KARAOKE_SECURE_COOKIES)" != false ] \
            || fail "интерфейс работает по https, а KARAOKE_SECURE_COOKIES=false — cookie сессии уходили бы и по http" ;;
esac

# Доверенный прокси — ровно шлюз сети compose (см. env.stand.example). С другим
# значением API видит всех клиентов одним адресом шлюза, и один скрипт
# исчерпывает ограничители входа и регистрации на всех сразу.
gateway="$(env_value KARAOKE_NETWORK_GATEWAY)"; gateway="${gateway:-172.30.0.1}"
[ "$(env_value KARAOKE_TRUSTED_PROXIES)" = "$gateway/32" ] \
    || fail "KARAOKE_TRUSTED_PROXIES должен быть ровно $gateway/32 (шлюз сети стенда, KARAOKE_NETWORK_GATEWAY)"
project="$(compose config --format json 2>/dev/null | sed -n 's/^ *"name": *"\([^"]*\)".*/\1/p' | head -n 1)"
net_gw="$(docker network inspect "${project:-karaoke}_default" --format '{{range .IPAM.Config}}{{.Gateway}}{{end}}' 2>/dev/null || true)"
if [ -n "$net_gw" ] && [ "$net_gw" != "$gateway" ]; then
    fail "сеть ${project:-karaoke}_default уже создана со шлюзом $net_gw, а в .env KARAOKE_NETWORK_GATEWAY=$gateway — пересоздайте сеть (docker compose down БЕЗ -v, затем деплой) или верните прежние значения"
fi

if [ -n "$(env_value KARAOKE_ADMIN_EMAIL)" ]; then
    v="$(env_value KARAOKE_ADMIN_PASSWORD)"
    [ "${#v}" -ge 12 ] || fail "KARAOKE_ADMIN_PASSWORD короче 12 символов — API не запустится"
fi
unset v cors

# Стенд обязан поднимать ровно те образы, которые готовит деплой.
images="$(compose config --images 2>/dev/null || true)"
for repo in karaoke-api karaoke-worker; do
    printf '%s\n' "$images" | grep -qx "$repo:current" \
        || fail "в $ROOT/docker-compose.yml ни один сервис не поднимается из $repo:current — нужен image: $repo:current и pull_policy: never без build:"
done

# Базовые образы, на которые опирается этот релиз (их имена — хеши входов).
. "$RELEASE_DIR/BASES"
for base in "$API_BASE" "$WORKER_BASE"; do
    docker image inspect "$base" >/dev/null 2>&1 || fail "нет базового образа $base — его собирает deploy.sh (или bootstrap.sh --base-only)"
done

PREVIOUS_ID="$(tail -n 1 "$HISTORY" 2>/dev/null || true)"

# --- Сборка образов релиза ------------------------------------------------------

# DIGEST_SCRIPT печатает один хеш содержимого перечисленных путей (файлы и
# каталоги, без __pycache__). Один и тот же текст выполняется на хосте и внутри
# образа (busybox или debian), поэтому только переносимые команды.
DIGEST_SCRIPT='for p in "$@"; do
    if [ -d "$p" ]; then (cd "$p" && find . -type f ! -path "*/__pycache__/*" ! -name "*.pyc" | LC_ALL=C sort         | while IFS= read -r f; do sha256sum "$f"; done)
    else sha256sum "$p" | cut -d" " -f1; fi
done | sha256sum | cut -c1-64'

# check_image_content сравнивает файлы релиза с тем, что попало в образ. Docker
# пересылает контекст сборки выборочно и может подставить файл прошлой сборки;
# образ с чужим кодом не должен дойти до переключения.
#   check_image_content <образ> <каталог контекста> <путь в контексте>=<путь в образе>...
check_image_content() {
    local image="$1" ctx="$2" pair host_paths="" image_paths="" want got
    shift 2
    for pair in "$@"; do
        host_paths="$host_paths $ctx/${pair%%=*}"
        image_paths="$image_paths ${pair#*=}"
    done
    # shellcheck disable=SC2086 # пути без пробелов, разбиение нужно
    want="$(sh -c "$DIGEST_SCRIPT" sh $host_paths)"
    # shellcheck disable=SC2086
    got="$(docker run --rm --entrypoint sh "$image" -c "$DIGEST_SCRIPT" sh $image_paths 2>/dev/null </dev/null || true)"
    [ -n "$want" ] && [ "$want" = "$got" ]
}

say "сборка образа karaoke-api:$RELEASE_ID"
docker build --quiet --pull=false --build-arg "API_BASE=$API_BASE" \
    -t "karaoke-api:$RELEASE_ID" "$RELEASE_DIR/api" >"$LOG_DIR/$RELEASE_ID.build.log" 2>&1 \
    || { tail -n 30 "$LOG_DIR/$RELEASE_ID.build.log" >&2; fail "образ API не собрался, переключение не выполнялось"; }

# Точка входа без ведущего слэша: одиночный аргумент /bin/sh Git Bash подменил
# бы на путь Windows при локальной отладке.
docker run --rm --entrypoint sh "karaoke-api:$RELEASE_ID" -c '
    test -x /usr/local/bin/api || { echo "нет исполняемого /usr/local/bin/api" >&2; exit 1; }
    test -s /app/web/dist/index.html || { echo "нет /app/web/dist/index.html — интерфейс не собран" >&2; exit 1; }
    test -s /app/RELEASE || { echo "нет /app/RELEASE" >&2; exit 1; }
    command -v curl >/dev/null || { echo "нет curl — HEALTHCHECK не сработает" >&2; exit 1; }
    # -h разбирает флаги и завершается, не читая ни настроек, ни базы: проверка,
    # что бинарник вообще исполняется на этом ядре (а не exec format error).
    rc=0; /usr/local/bin/api -h >/dev/null 2>&1 || rc=$?
    [ "$rc" -eq 0 ] || [ "$rc" -eq 2 ] || { echo "api не запускается в образе (код $rc)" >&2; exit 1; }
' || fail "образ karaoke-api:$RELEASE_ID собран неполным, переключение не выполнялось"
check_image_content "karaoke-api:$RELEASE_ID" "$RELEASE_DIR/api" web/dist=/app/web/dist RELEASE=/app/RELEASE     || fail "в образе karaoke-api:$RELEASE_ID не те файлы интерфейса, что в релизе (кэш контекста docker), переключение не выполнялось"

say "сборка образа karaoke-worker:$RELEASE_ID (с проверкой импорта всех адаптеров)"
docker build --pull=false --build-arg "WORKER_BASE=$WORKER_BASE" \
    -t "karaoke-worker:$RELEASE_ID" "$RELEASE_DIR/worker" >>"$LOG_DIR/$RELEASE_ID.build.log" 2>&1 \
    || {
        tail -n 40 "$LOG_DIR/$RELEASE_ID.build.log" >&2
        if grep -q 'Illegal instruction' "$LOG_DIR/$RELEASE_ID.build.log"; then
            printf 'ПОДСКАЗКА: процессор сервера (%s) не поддерживает инструкции, с которыми собрана одна из библиотек воркера; см. deploy/README.md, раздел «Процессор без AVX»\n' \
                "$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')" >&2
        fi
        fail "образ воркера не собрался или не прошёл проверку импорта, переключение не выполнялось"
    }
check_image_content "karaoke-worker:$RELEASE_ID" "$RELEASE_DIR/worker" \
    karaoke_worker=/app/worker/karaoke_worker contracts=/app/contracts RELEASE=/app/RELEASE \
    || fail "в образе karaoke-worker:$RELEASE_ID не тот код воркера, что в релизе (кэш контекста docker), переключение не выполнялось"

# --- Инфраструктура -------------------------------------------------------------
#
# postgres и MinIO поднимаются (или остаются как есть) до переключения: на
# первом деплое их ещё нет, а API без бакета не стартует.

say "postgres и MinIO"
compose up -d --wait postgres minio >"$LOG_DIR/$RELEASE_ID.infra.log" 2>&1 \
    || { tail -n 30 "$LOG_DIR/$RELEASE_ID.infra.log" >&2; fail "postgres или MinIO не поднялись — переключение не выполнялось"; }
compose run --rm --no-deps minio-init >>"$LOG_DIR/$RELEASE_ID.infra.log" 2>&1 \
    || { tail -n 30 "$LOG_DIR/$RELEASE_ID.infra.log" >&2; fail "не удалось создать или проверить бакет — переключение не выполнялось"; }

# --- Дамп базы ----------------------------------------------------------------
#
# Откат образа НЕ откатывает схему: миграции goose применяются при старте API и
# идут только вперёд. Дамп — единственный способ вернуться назад по данным.
# Бакет MinIO в дамп не входит (см. README, «Что нужно знать про откат»).

if [ "$SKIP_BACKUP" = "1" ]; then
    say "дамп базы пропущен (--skip-backup)"
else
    BACKUP_FILE="$BACKUP_DIR/$RELEASE_ID.sql.gz"
    say "дамп базы в backups/$(basename "$BACKUP_FILE")"
    if compose exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists' \
        2>"$LOG_DIR/$RELEASE_ID.pg_dump.log" | gzip -6 > "$BACKUP_FILE.part"; then
        mv "$BACKUP_FILE.part" "$BACKUP_FILE"
    else
        rm -f "$BACKUP_FILE.part"
        fail "не удалось снять дамп базы, деплой остановлен (журнал: $LOG_DIR/$RELEASE_ID.pg_dump.log). Выложить без дампа: --skip-backup"
    fi
fi

# Задача в работе прервётся при пересоздании воркера: SIGTERM даёт доработать
# текущему шагу (до 60 с), а остаток задачи подхватится после истечения аренды.
leased="$(printf "select count(*) from jobs where status = 'leased';\n" \
    | compose exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -tA' 2>/dev/null | tr -d ' \r' || true)"
case "$leased" in
    ''|0) : ;;
    *) say "внимание: задач в работе у воркера — $leased; текущая будет прервана и продолжится после истечения аренды" ;;
esac

# --- Переключение API -------------------------------------------------------------

say "переключение karaoke-api:current"
docker tag "karaoke-api:$RELEASE_ID" karaoke-api:current
SWITCHED="api"
if ! compose up -d --no-deps --force-recreate api >"$LOG_DIR/$RELEASE_ID.up.log" 2>&1; then
    tail -n 20 "$LOG_DIR/$RELEASE_ID.up.log" >&2 || true
    rollback_to_previous "docker compose up api не выполнился (журнал: $LOG_DIR/$RELEASE_ID.up.log)"
fi
# Здесь не откат, а отказ: контейнер не на нашем образе — значит, на стенде
# ничего не переключилось, чинить надо docker-compose.yml.
reason="$(check_image_in_use api karaoke-api)" || fail "$reason. Релиз $RELEASE_ID не используется, стенд работает на прежнем коде"

say "ожидание живучести API (до ${HEALTH_TIMEOUT} с; включает миграции базы)"
reason="$(wait_healthy api "$HEALTH_TIMEOUT")" || rollback_to_previous "$reason"

# --- Проверка контуров API ------------------------------------------------------
#
# /healthz говорит «процесс жив и миграции прошли», но ничего не знает ни о
# смонтированных маршрутах, ни о собранном интерфейсе.

cid="$(container_of api)"
http_code() { docker exec "$cid" sh -c "curl -sS -o /dev/null -w '%{http_code}' --max-time 10 $1 http://127.0.0.1:8080$2 2>/dev/null || echo 000"; }

# 1. Маршруты пользователей смонтированы: без сессии /v1/auth/me — 401 (без
#    сервиса аутентификации там был бы 404 в формате JSON).
code="$(http_code "" /v1/auth/me)"
[ "$code" = 401 ] || rollback_to_previous "API не отвечает как положено: /v1/auth/me без сессии дал $code вместо 401"

# 2. Маршруты воркера смонтированы и закрыты токеном.
code="$(http_code "-X POST" /internal/v1/jobs/claim)"
[ "$code" = 401 ] || rollback_to_previous "маршруты воркера не отвечают как положено: /internal/v1/jobs/claim без токена дал $code вместо 401"

# 3. Интерфейс отдаётся, и это именно он, вместе со своим скриптом: без модуля
#    браузер покажет пустой экран при healthy сервере.
page="$(docker exec "$cid" sh -c 'curl -fsS --max-time 10 http://127.0.0.1:8080/ 2>/dev/null || true')"
case "$page" in
    *'<title>Karaoke'*) : ;;
    *) rollback_to_previous "интерфейс не отдаётся: в ответе на / нет страницы Karaoke (получено: ${page:0:120})" ;;
esac
entry="$(printf '%s' "$page" | grep -o 'src="/assets/[^"]*\.js"' | head -n 1 | sed 's/^src="//; s/"$//')"
[ -n "$entry" ] || rollback_to_previous "в index.html нет ссылки на скрипт /assets/*.js — интерфейс собран неправильно"
info="$(docker exec "$cid" sh -c "curl -sS -o /dev/null -w '%{http_code} %{content_type}' --max-time 10 http://127.0.0.1:8080$entry 2>/dev/null || echo '000 -'")"
case "$info" in
    200*javascript*) : ;;
    *) rollback_to_previous "скрипт интерфейса $entry вернул «$info» вместо 200 с типом JavaScript" ;;
esac

# --- Переключение воркера ---------------------------------------------------------

say "переключение karaoke-worker:current"
docker tag "karaoke-worker:$RELEASE_ID" karaoke-worker:current
SWITCHED="api worker"
if ! compose up -d --no-deps --force-recreate worker >>"$LOG_DIR/$RELEASE_ID.up.log" 2>&1; then
    tail -n 20 "$LOG_DIR/$RELEASE_ID.up.log" >&2 || true
    rollback_to_previous "docker compose up worker не выполнился (журнал: $LOG_DIR/$RELEASE_ID.up.log)"
fi
reason="$(check_image_in_use worker karaoke-worker)" || rollback_to_previous "$reason"

say "ожидание живучести воркера (до ${HEALTH_TIMEOUT} с)"
reason="$(wait_healthy worker "$HEALTH_TIMEOUT")" || rollback_to_previous "$reason"

# --- Фиксация -----------------------------------------------------------------

printf '%s\n' "$RELEASE_ID" >> "$HISTORY"
say "релиз $RELEASE_ID активен"

# --- Уборка -------------------------------------------------------------------
#
# Ошибка уборки не должна помечать успешный деплой как неудачный. Порядок
# релизов берётся из history, а не из времени изменения каталогов.

set +e
{
    keep_list="$(tail -n "$KEEP_RELEASES" "$HISTORY" | sort -u)"
    keep_bases="$API_BASE $WORKER_BASE"
    for dir in "$ROOT"/releases/*/; do
        [ -d "$dir" ] || continue
        id="$(basename "$dir")"
        if [ "$id" = "$RELEASE_ID" ] || printf '%s\n' "$keep_list" | grep -qx "$id"; then
            if [ -f "$dir/BASES" ]; then
                keep_bases="$keep_bases $(sh -c ". '$dir/BASES'; echo \"\$API_BASE \$WORKER_BASE\"")"
            fi
            continue
        fi
        rm -rf "$dir"
        # Образы сравниваются по идентификатору, а не по тегу: тег current и тег
        # релиза указывают на один образ, и удаление «лишнего» сняло бы рабочий.
        for repo in karaoke-api karaoke-worker; do
            img="$(docker image inspect "$repo:$id" --format '{{.Id}}' 2>/dev/null)"
            cur="$(docker image inspect "$repo:current" --format '{{.Id}}' 2>/dev/null)"
            [ -n "$img" ] && [ "$img" != "$cur" ] && docker image rm "$repo:$id"
        done
    done
    # Старые базовые образы: снимается только тег. Слои, на которых стоят
    # оставшиеся образы релизов, docker не удалит.
    for base in $(for r in karaoke-api-base karaoke-worker-base; do
                      docker image ls --format '{{.Repository}}:{{.Tag}}' "$r"
                  done 2>/dev/null); do
        case " $keep_bases " in *" $base "*) continue ;; esac
        docker image rm "$base"
    done
    ls -1t "$BACKUP_DIR"/*.sql.gz 2>/dev/null | tail -n +$((KEEP_BACKUPS + 1)) | xargs -r rm -f
    ls -1t "$LOG_DIR"/*.log 2>/dev/null | tail -n +201 | xargs -r rm -f
    if [ "$(wc -l < "$HISTORY")" -gt 200 ]; then
        tail -n 100 "$HISTORY" > "$HISTORY.tmp" && mv "$HISTORY.tmp" "$HISTORY"
    fi
} >/dev/null 2>&1
set -e

exit 0
