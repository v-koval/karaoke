#!/usr/bin/env bash
# Откат стенда Karaoke на предыдущий релиз. Запускается на машине разработчика:
#
#   ./deploy/rollback.sh                     на предыдущий релиз
#   ./deploy/rollback.sh --list              показать релизы и дампы на стенде
#   ./deploy/rollback.sh <release-id>        на конкретный релиз
#
# Откат переставляет теги karaoke-api:current и karaoke-worker:current на образы
# выбранного релиза и пересоздаёт оба контейнера. Схема базы при этом НЕ
# откатывается: миграции goose идут только вперёд. Если новая версия успела
# изменить схему, старый код может с ней не заработать — тогда нужен дамп из
# <REMOTE_ROOT>/backups (подсказка — в выводе --list).

set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

TARGET=""
LIST_ONLY=0
for arg in "$@"; do
    case "$arg" in
        --list)    LIST_ONLY=1 ;;
        -h|--help) sed -n '2,13p' "$0"; exit 0 ;;
        -*)        fail "неизвестный параметр: $arg" ;;
        *)         TARGET="$arg" ;;
    esac
done
case "$TARGET" in
    *[!A-Za-z0-9-]*) fail "идентификатор релиза может содержать только буквы, цифры и дефис: $TARGET" ;;
esac

load_config

if [ "$LIST_ONLY" -eq 1 ]; then
    step "Релизы на стенде (=> — активный)"
    rsh "
cd '$REMOTE_ROOT'
current=\$(tail -n 1 releases/history 2>/dev/null || echo нет)
# Каждый релиз — один раз, в порядке последней активации.
tac releases/history 2>/dev/null | awk 'NF && !seen[\$0]++' | head -n 20 | tac | while read -r id; do
    mark='  '
    [ \"\$id\" = \"\$current\" ] && mark='=>'
    if docker image inspect \"karaoke-api:\$id\" >/dev/null 2>&1 && docker image inspect \"karaoke-worker:\$id\" >/dev/null 2>&1; then
        echo \"\$mark \$id\"
    else
        echo \"\$mark \$id (образы удалены — откат невозможен)\"
    fi
done
echo
echo 'Дампы базы:'
ls -1t backups/*.sql.gz 2>/dev/null | head -n 10 | sed 's|^|  |' || echo '  нет'
echo
echo 'Восстановление базы из дампа (остановит API и воркер):'
echo '  cd $REMOTE_ROOT && docker compose stop worker api'
echo '  gunzip -c backups/<файл>.sql.gz | docker compose exec -T postgres sh -c '\''psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\"'\'''
echo '  docker compose start api worker'
"
    exit 0
fi

step "Откат"
rsh "
exec 9>'$REMOTE_ROOT/.deploy.lock'
flock -w 600 9 || { echo '$LOCK_BUSY' >&2; exit 1; }

cd '$REMOTE_ROOT'
current=\$(tail -n 1 releases/history 2>/dev/null || true)
target='$TARGET'

if [ -z \"\$target\" ]; then
    # Предыдущий релиз — последняя строка history, отличная от активной.
    target=\$(grep -v -x \"\$current\" releases/history 2>/dev/null | grep . | tail -n 1 || true)
    [ -n \"\$target\" ] || { echo 'в истории нет релиза, на который можно откатиться' >&2; exit 1; }
fi
if [ \"\$target\" = \"\$current\" ]; then
    echo \"релиз \$target и так активен\" >&2
    exit 1
fi
for repo in karaoke-api karaoke-worker; do
    docker image inspect \"\$repo:\$target\" >/dev/null 2>&1 \
        || { echo \"образа \$repo:\$target нет — выложите эту версию заново через deploy.sh\" >&2; exit 1; }
done

wait_healthy() {
    deadline=\$(( \$(date +%s) + $HEALTH_TIMEOUT ))
    while :; do
        cid=\$(docker compose ps -q \"\$1\" 2>/dev/null | head -n 1)
        state=\$(docker inspect --format '{{.State.Health.Status}}' \"\$cid\" 2>/dev/null || echo отсутствует)
        [ \"\$state\" = healthy ] && return 0
        if [ \"\$(date +%s)\" -ge \"\$deadline\" ]; then
            echo \"\$1 не стал healthy за $HEALTH_TIMEOUT с (состояние: \$state)\" >&2
            docker compose logs --tail 30 \"\$1\" >&2 || true
            return 1
        fi
        sleep 3
    done
}

echo \"  с \$current на \$target\"
docker tag \"karaoke-api:\$target\" karaoke-api:current
docker tag \"karaoke-worker:\$target\" karaoke-worker:current
for svc in api worker; do
    docker compose up -d --no-deps --force-recreate \$svc >>logs/rollback.log 2>&1 || {
        echo \"не удалось пересоздать \$svc, журнал: logs/rollback.log\" >&2
        tail -n 20 logs/rollback.log >&2
        exit 1
    }
    wait_healthy \$svc
done

# Старый код на новой схеме поднимается и отвечает на /healthz, а ломается
# позже, на первом запросе к изменившейся таблице. Маршруты проверяются так же,
# как при выкладке.
cid=\$(docker compose ps -q api 2>/dev/null | head -n 1)
me=\$(docker exec \"\$cid\" sh -c 'curl -sS -o /dev/null -w \"%{http_code}\" --max-time 10 http://127.0.0.1:8080/v1/auth/me 2>/dev/null || echo 000')
if [ \"\$me\" != '401' ]; then
    echo \"внимание: API живой, но /v1/auth/me отвечает \$me вместо 401 — API поднялся не полностью\" >&2
fi

# Активным становится тот релиз, на который откатились: иначе следующий откат
# считал бы предыдущим уже снятую версию.
printf '%s\n' \"\$target\" >> releases/history
echo \"  откат выполнен, активен \$target\"
"

say ""
say "Напоминание: схема базы не откатывалась. Миграции goose идут только вперёд, и"
say "старый код мог не знать про изменившиеся таблицы: если интерфейс отвечает"
say "ошибками, восстановите базу из дампа — подсказка в ./deploy/rollback.sh --list"
