#!/usr/bin/env bash
# Выкладка Karaoke на стенд. Запускается на машине разработчика:
#
#   ./deploy/deploy.sh                 обычная выкладка
#   ./deploy/deploy.sh --skip-tests    без прогона тестов
#   ./deploy/deploy.sh --skip-backup   без дампа базы перед переключением
#   ./deploy/deploy.sh --dry-run       собрать пакет и остановиться, не трогая сервер
#
# Что происходит:
#   1. проверки: конфигурация, инструменты, сервер, место на диске;
#   2. тесты на этой машине: Go, воркер (pytest, без slow), интерфейс (vitest);
#   3. сборка: бинарник API под linux/amd64, интерфейс (npm run build), код
#      воркера и контракты;
#   4. если на сервере нет базовых образов этой версии зависимостей —
#      их сборка там же (первый раз и после правки worker/uv.lock — долго);
#   5. передача пакета одним ssh-потоком с проверкой sha256;
#   6. на сервере (release.sh): сборка образов релиза, дамп базы, переключение
#      API, проверка, переключение воркера, проверка, при неудаче — откат.
#
# Чего скрипт не делает никогда: не пишет в <REMOTE_ROOT>/.env и
# <REMOTE_ROOT>/docker-compose.yml и не трогает конфигурацию nginx.

set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

SKIP_TESTS=0
SKIP_BACKUP=0
DRY_RUN=0
for arg in "$@"; do
    case "$arg" in
        --skip-tests)  SKIP_TESTS=1 ;;
        --skip-backup) SKIP_BACKUP=1 ;;
        --dry-run)     DRY_RUN=1 ;;
        -h|--help)     sed -n '2,22p' "$0"; exit 0 ;;
        *) fail "неизвестный параметр: $arg" ;;
    esac
done

load_config
require_tools go node npm git tar xz sha256sum

build_origin
base_tags

say "Релиз:  $RELEASE_ID"
say "Стенд:  $SSH_USER@$SSH_HOST:$REMOTE_ROOT"
say "Сборка: linux/$TARGET_ARCH ($DIRTY_NOTE)"

# --- Проверки до сборки -------------------------------------------------------
#
# Дёшево и отсекает заведомо бессмысленную сборку. Полный набор проверок .env
# делает release.sh на сервере.

MISSING_BASES=""
if [ "$DRY_RUN" -eq 0 ]; then
    step "Проверка сервера"
    check_remote_basics
    MISSING_BASES="$(missing_bases)"
    # Базовый образ воркера — около 6 ГБ плюс слои сборки; образ релиза и дамп
    # базы — сотни мегабайт. Медиа пользователей живут в томе MinIO на том же
    # разделе, поэтому запас нужен и под них.
    need_mb=4096
    case "$MISSING_BASES" in *karaoke-worker-base*) need_mb=16384 ;; esac
    rsh "
    [ -f '$REMOTE_ROOT/docker-compose.yml' ] || { echo 'нет $REMOTE_ROOT/docker-compose.yml — выполните ./deploy/bootstrap.sh' >&2; exit 1; }
    [ -f '$REMOTE_ROOT/.env' ] || { echo 'нет $REMOTE_ROOT/.env — выполните ./deploy/bootstrap.sh' >&2; exit 1; }
    images=\$(docker compose --project-directory '$REMOTE_ROOT' -f '$REMOTE_ROOT/docker-compose.yml' config --images 2>/dev/null || true)
    for repo in karaoke-api karaoke-worker; do
        printf '%s\n' \"\$images\" | grep -qx \"\$repo:current\" || {
            echo \"в $REMOTE_ROOT/docker-compose.yml ни один сервис не поднимается из \$repo:current — деплой собрал бы образ, которым никто не пользуется\" >&2
            exit 1
        }
    done
    if [ -n \"\$(LC_ALL=C tr -dc '\r' < '$REMOTE_ROOT/.env')\" ]; then
        echo 'в $REMOTE_ROOT/.env есть символы CR: пароли получат завершающий \\r' >&2
        exit 1
    fi
    grep -q 'ЗАМЕНИТЕ' '$REMOTE_ROOT/.env' && { echo 'в $REMOTE_ROOT/.env остались незаполненные значения (ЗАМЕНИТЕ-...)' >&2; exit 1; }
    docker_root=\$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || true)
    [ -d \"\$docker_root\" ] || docker_root='$REMOTE_ROOT'
    free_mb=\$(df -Pk \"\$docker_root\" | awk 'NR==2{print int(\$4/1024)}')
    [ \"\$free_mb\" -ge $need_mb ] || { echo \"в разделе docker свободно \${free_mb} МиБ — нужно не меньше $need_mb\" >&2; exit 1; }
    echo \"  проверки пройдены, свободно \${free_mb} МиБ\"
    "
    [ -n "${MISSING_BASES// /}" ] && say "  на сервере нет: $MISSING_BASES— будут собраны перед выкладкой"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
PAYLOAD="$WORK/payload"
mkdir -p "$PAYLOAD/api/web" "$PAYLOAD/worker"

# quiet_run <журнал> <образец итога> <команда…> — вывод команды уходит в
# журнал; при успехе печатается последняя строка, подходящая под образец (итог
# прогона), при провале — хвост журнала.
quiet_run() {
    local log="$1" summary="$2"; shift 2
    if "$@" >"$log" 2>&1; then
        [ -z "$summary" ] || say "    $(grep -E "$summary" "$log" | tail -n 1 | sed 's/^[[:space:]]*//')"
    else
        tail -n 60 "$log" >&2
        return 1
    fi
}

# --- Тесты ---------------------------------------------------------------------

if [ "$SKIP_TESTS" -eq 1 ]; then
    warn "тесты пропущены (--skip-tests)"
else
    step "Тесты на этой машине"
    if [ -z "${KARAOKE_TEST_DATABASE_URL:-}" ]; then
        warn "KARAOKE_TEST_DATABASE_URL не задан — интеграционные тесты Go с базой пропустят себя"
    fi
    say "  go test ./..."
    ( cd "$REPO_ROOT" && quiet_run "$WORK/go-test.log" '' go test ./... ) \
        || fail "тесты Go не прошли, выкладка отменена (пропустить: --skip-tests)"
    say "    пакетов с тестами: $(grep -c '^ok' "$WORK/go-test.log"), все прошли"
    # Тесты интерфейса идут ниже, в чистой копии web/ при сборке.
    if command -v uv >/dev/null 2>&1; then
        say "  worker: pytest -m 'not slow'"
        ( cd "$REPO_ROOT" && quiet_run "$WORK/worker-test.log" 'passed|failed' uv run --locked --directory worker pytest -q -m "not slow" ) \
            || fail "тесты воркера не прошли, выкладка отменена"
    else
        warn "нет uv — тесты воркера пропущены (установить: https://docs.astral.sh/uv/)"
    fi
fi

# --- Сборка API ------------------------------------------------------------------

step "Сборка API linux/$TARGET_ARCH"
( cd "$REPO_ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$TARGET_ARCH" \
    go build -trimpath -ldflags="-s -w" -o "$PAYLOAD/api/api" ./cmd/api ) \
    || fail "сборка API не удалась"
say "  бинарник: $(( $(wc -c < "$PAYLOAD/api/api") / 1048576 )) МиБ"

# --- Сборка интерфейса -------------------------------------------------------------

# Исходники копируются выборочно: отслеживаемые git файлы и новые
# неигнорируемые — то же, что увидел бы коммит. node_modules, dist,
# __pycache__ и прочий мусор рабочего дерева в сборку и на стенд не едут.
# Содержимое — из рабочего дерева (незакоммиченные правки дают пометку -dirty).
copy_tracked() {
    local dest="$1"; shift
    local f n=0
    while IFS= read -r -d '' f; do
        [ -f "$REPO_ROOT/$f" ] || continue   # удалён в рабочем дереве
        mkdir -p "$dest/$(dirname "$f")"
        cp "$REPO_ROOT/$f" "$dest/$f"
        n=$((n + 1))
    done < <(git -C "$REPO_ROOT" ls-files -z --cached --others --exclude-standard -- "$@")
    [ "$n" -gt 0 ] || fail "не найдено файлов: $*"
    say "  $*: $n файлов"
}

step "Сборка интерфейса"
# Как в deploy/api.Dockerfile: отдельная копия web/ и contracts/ с чистой
# установкой зависимостей по package-lock.json. Локальные web/node_modules и
# web/dist не используются и не меняются — сборка не зависит от того, что и
# какой версией npm там когда-то ставилось.
copy_tracked "$WORK/websrc" web contracts
WEB="$WORK/websrc/web"
say "  npm ci"
( cd "$WEB" && npm ci --no-audit --no-fund --loglevel=error >/dev/null ) || fail "npm ci не удался"

# Закоммиченные типы редактора обязаны совпадать с контрактами (генерация
# детерминирована). Сравнение без CR: в рабочем дереве Windows файл с CRLF,
# генератор пишет LF.
cp "$WEB/src/editor/types.ts" "$WORK/types.ts.committed"
( cd "$WEB" && npm run --silent generate:contracts >/dev/null ) || fail "npm run generate:contracts не выполнился"
cmp -s <(tr -d '\r' < "$WEB/src/editor/types.ts") <(tr -d '\r' < "$WORK/types.ts.committed") \
    || fail "web/src/editor/types.ts разошёлся с contracts/ — выполните в web/ npm run generate:contracts и закоммитьте результат"

if [ "$SKIP_TESTS" -eq 0 ]; then
    say "  npm test"
    ( cd "$WEB" && quiet_run "$WORK/web-test.log" '^[[:space:]]*Tests[[:space:]]' npm test --silent ) || fail "тесты интерфейса не прошли, выкладка отменена (пропустить: --skip-tests)"
fi
say "  npm run build"
( cd "$WEB" && npm run --silent build ) >"$WORK/web-build.log" 2>&1     || { tail -n 40 "$WORK/web-build.log" >&2; fail "сборка интерфейса не удалась"; }
[ -s "$WEB/dist/index.html" ] || fail "после сборки нет web/dist/index.html"
cp -R "$WEB/dist" "$PAYLOAD/api/web/dist"
say "  интерфейс: $(du -sk "$PAYLOAD/api/web/dist" | awk '{print $1}') КиБ"

# --- Код воркера -----------------------------------------------------------------

step "Код воркера и контракты"
copy_tracked "$WORK/src" worker/karaoke_worker contracts
mv "$WORK/src/worker/karaoke_worker" "$PAYLOAD/worker/karaoke_worker"
mv "$WORK/src/contracts" "$PAYLOAD/worker/contracts"
find "$PAYLOAD/worker" \( -name '__pycache__' -o -name '*.pyc' \) -prune -exec rm -rf {} +

# --- Пакет релиза ------------------------------------------------------------------

step "Сборка пакета релиза"
# CRLF в Dockerfile и скриптах сделал бы их неработоспособными на сервере.
tr -d '\r' < "$STAND_DIR/api.Dockerfile"    > "$PAYLOAD/api/Dockerfile"
tr -d '\r' < "$STAND_DIR/worker.Dockerfile" > "$PAYLOAD/worker/Dockerfile"
tr -d '\r' < "$DEPLOY_DIR/release.sh"       > "$PAYLOAD/release.sh"
chmod 0755 "$PAYLOAD/release.sh"

cat > "$PAYLOAD/BASES" <<EOF
API_BASE=$API_BASE
WORKER_BASE=$WORKER_BASE
EOF

cat > "$PAYLOAD/RELEASE" <<EOF
release_id=$RELEASE_ID
commit=$COMMIT
dirty=$([ -n "$DIRTY" ] && echo да || echo нет)
built_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
built_by=${USER:-${USERNAME:-неизвестно}}@$(hostname 2>/dev/null || echo неизвестно)
go_version=$(go version | awk '{print $3}')
node_version=$(node --version)
api_base=$API_BASE
worker_base=$WORKER_BASE
target=linux/$TARGET_ARCH
EOF
cp "$PAYLOAD/RELEASE" "$PAYLOAD/api/RELEASE"
cp "$PAYLOAD/RELEASE" "$PAYLOAD/worker/RELEASE"

# Защита от ошибки в самом скрипте: архив с такими файлами перезаписал бы
# настройки стенда или унёс бы секреты разработчика.
BAD="$(cd "$PAYLOAD" && find . \( -name '.env' -o -name '.env.*' -o -name 'docker-compose*.yml' -o -name 'deploy.conf' -o -name 'id_*' \) -print)"
[ -z "$BAD" ] || fail "в пакет попали файлы настроек: $BAD"

ARCHIVE="$WORK/$RELEASE_ID.tar.xz"
make_archive "$PAYLOAD" "$ARCHIVE"
SHA="$(sha256_of "$ARCHIVE")"
SIZE_KIB=$(( $(wc -c < "$ARCHIVE") / 1024 ))
say "  пакет: ${SIZE_KIB} КиБ, sha256 ${SHA:0:16}…"

if [ "$DRY_RUN" -eq 1 ]; then
    OUT="$REPO_ROOT/$RELEASE_ID.tar.xz"
    cp "$ARCHIVE" "$OUT"
    step "Проверочный прогон"
    say "  пакет сохранён: $OUT"
    say "  базовые образы: $API_BASE, $WORKER_BASE"
    say "  сервер не затронут"
    exit 0
fi

# --- Базовые образы ------------------------------------------------------------------

if [ -n "${MISSING_BASES// /}" ]; then
    step "Базовые образы"
    ensure_bases
fi

# --- Передача -----------------------------------------------------------------

step "Передача пакета"
rsh "mkdir -p '$REMOTE_ROOT/incoming'"
send_verified "$ARCHIVE" "$REMOTE_ROOT/incoming/$RELEASE_ID.tar.xz" "$SHA"

# --- Выкладка -----------------------------------------------------------------
#
# flock: два одновременных деплоя перетирали бы теги :current и пересоздавали
# контейнеры навстречу друг другу. Второй запуск ждёт до 10 минут.

step "Выкладка на стенде"
rsh "
exec 9>'$REMOTE_ROOT/.deploy.lock'
if ! flock -w 600 9; then
    rm -f '$REMOTE_ROOT/incoming/$RELEASE_ID.tar.xz'
    echo '$LOCK_BUSY' >&2
    exit 1
fi
release='$REMOTE_ROOT/releases/$RELEASE_ID'
rm -rf \"\$release\"
mkdir -p \"\$release\"
# -m: файлы получают время распаковки, а не нулевое время из детерминированного
# архива. Docker пересылает контекст сборки выборочно и файл с тем же размером
# и временем считает неизменённым: без -m в образ попадал index.html прошлого
# релиза (той же длины), и так же мог остаться старым код воркера.
if ! tar -xmJf '$REMOTE_ROOT/incoming/$RELEASE_ID.tar.xz' -C \"\$release\" --no-same-owner; then
    rm -rf \"\$release\" '$REMOTE_ROOT/incoming/$RELEASE_ID.tar.xz'
    echo 'пакет не распаковался' >&2
    exit 1
fi
rm -f '$REMOTE_ROOT/incoming/$RELEASE_ID.tar.xz'

export KEEP_RELEASES='$KEEP_RELEASES'
export KEEP_BACKUPS='$KEEP_BACKUPS'
export HEALTH_TIMEOUT='$HEALTH_TIMEOUT'
export SKIP_BACKUP='$SKIP_BACKUP'
# stdin отвязан: этот скрипт сам пришёл через stdin (bash -s), и любая
# команда, читающая stdin (docker compose exec/run), съела бы его остаток.
bash \"\$release/release.sh\" </dev/null
"

# --- Итог ---------------------------------------------------------------------

step "Состояние стенда"
rsh "
cd '$REMOTE_ROOT'
docker compose ps --format 'table {{.Service}}\t{{.Status}}\t{{.Ports}}' 2>/dev/null || docker compose ps
echo
echo '  активный релиз: '\$(tail -n 1 releases/history)
schema=\$(docker compose exec -T postgres sh -c 'psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tAc \"select max(version_id) from goose_db_version\"' </dev/null 2>/dev/null | tr -d ' \r' || true)
[ -n \"\$schema\" ] && echo \"  версия схемы базы: \$schema\"
true
"

PUBLIC_URL="$(rsh "grep -m1 '^KARAOKE_CORS_ORIGINS=' '$REMOTE_ROOT/.env' | cut -d= -f2- | tr -d \"'\\\"\" | cut -d, -f1" 2>/dev/null || true)"
say ""
say "Готово. Релиз $RELEASE_ID выложен."
[ -n "$PUBLIC_URL" ] && say "Интерфейс: $PUBLIC_URL"
say "Откат:     ./deploy/rollback.sh  (из PowerShell: .\\deploy\\rollback.cmd)"
