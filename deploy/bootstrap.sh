#!/usr/bin/env bash
# Разовая подготовка сервера стенда Karaoke. Запускается на машине разработчика:
#
#   ./deploy/bootstrap.sh                 всё: проверки, каталоги, файлы, образы
#   ./deploy/bootstrap.sh --base-only     только базовые образы (недостающие)
#   ./deploy/bootstrap.sh --rebuild-base  пересобрать базовые образы заново
#                                         (например, ради обновлений alpine/debian)
#
# Создаёт структуру каталогов, кладёт docker-compose.yml и .env (только если их
# там ещё нет — существующие никогда не перезаписываются), скачивает образы
# postgres и MinIO и собирает базовые образы API и воркера.
#
# Повторный запуск безопасен: он ничего не портит и лишь досоздаёт недостающее.

set -euo pipefail
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib.sh"

BASE_ONLY=0
REBUILD=""
for arg in "$@"; do
    case "$arg" in
        --base-only)    BASE_ONLY=1 ;;
        --rebuild-base) BASE_ONLY=1; REBUILD=force ;;
        -h|--help) sed -n '2,14p' "$0"; exit 0 ;;
        *) fail "неизвестный параметр: $arg" ;;
    esac
done

load_config

step "Проверка сервера $SSH_USER@$SSH_HOST"
rsh "
command -v docker >/dev/null 2>&1 || { echo 'на сервере нет docker' >&2; exit 1; }
docker compose version >/dev/null 2>&1 || { echo 'на сервере нет docker compose v2 (плагин compose)' >&2; exit 1; }
docker info >/dev/null 2>&1 || { echo 'нет доступа к docker: добавьте пользователя в группу docker' >&2; exit 1; }
command -v flock >/dev/null 2>&1 || { echo 'на сервере нет flock (пакет util-linux)' >&2; exit 1; }
echo \"  docker: \$(docker --version)\"
echo \"  compose: \$(docker compose version --short)\"
echo \"  архитектура: \$(uname -m)\"
echo \"  ядер: \$(nproc), память: \$(free -m 2>/dev/null | awk '/^Mem:/{print \$2\" МиБ\"}')\"
"
check_remote_basics

step "Структура каталогов в $REMOTE_ROOT"
rsh "
mkdir -p '$REMOTE_ROOT'/releases '$REMOTE_ROOT'/backups '$REMOTE_ROOT'/logs '$REMOTE_ROOT'/incoming
touch '$REMOTE_ROOT/releases/history'
chmod 0750 '$REMOTE_ROOT'
echo '  готово'
"

if [ "$BASE_ONLY" -eq 0 ]; then
    step "Файлы настройки (существующие не перезаписываются)"
    missing="$(rsh "
    for f in docker-compose.yml .env; do
        [ -f '$REMOTE_ROOT'/\$f ] || printf '%s ' \$f
    done
    ")"
    for name in docker-compose.yml .env; do
        case " $missing " in
            *" $name "*) ;;
            *) say "  $name уже есть — не тронут"; continue ;;
        esac
        case "$name" in
            docker-compose.yml) src="$DEPLOY_DIR/docker-compose.stand.yml" ;;
            .env)               src="$DEPLOY_DIR/env.stand.example" ;;
        esac
        say "  установка $name из $(basename "$src")"
        # tr -d '\r': файл в рабочем дереве Windows может быть с CRLF, а пароль
        # с завершающим \r молча не подходит ни postgres, ни MinIO.
        tr -d '\r' < "$src" \
            | send_stdin "umask 077; cat > '$REMOTE_ROOT/$name' && chmod 0600 '$REMOTE_ROOT/$name'"
    done

    step "Занятые порты"
    # Порты берутся из .env стенда (умолчания — как в docker-compose.stand.yml).
    # Занятый порт docker compose обнаружит уже после переключения тега — в
    # самой неудобной точке; проверка здесь снимает этот класс отказа.
    rsh "
    port_of() { v=\$(grep -m1 \"^\$1=\" '$REMOTE_ROOT/.env' | cut -d= -f2- | tr -d \"'\\\"\"); echo \"\${v:-\$2}\"; }
    for p in \$(port_of KARAOKE_API_PORT 8096) \$(port_of KARAOKE_MINIO_API_PORT 8097) \$(port_of KARAOKE_MINIO_CONSOLE_PORT 8098); do
        if ss -ltn 2>/dev/null | awk '{print \$4}' | grep -Eq \"[:.]\$p\\\$\"; then
            if docker ps --format '{{.Ports}}' | grep -q \"127.0.0.1:\$p->\"; then
                echo \"  \$p занят контейнером (если это этот же стенд — всё в порядке)\"
            else
                echo \"  внимание: порт \$p занят — поправьте его в .env и в nginx\"
            fi
        else
            echo \"  \$p свободен\"
        fi
    done
    "

    step "Образы postgres и MinIO"
    rsh "
cd '$REMOTE_ROOT'
if docker compose pull postgres minio >logs/pull.log 2>&1; then
    echo '  на месте'
else
    echo '  не скачались (журнал logs/pull.log) — compose попробует ещё раз при первом деплое' >&2
    tail -n 5 logs/pull.log >&2
fi
"
fi

step "Базовые образы"
ensure_bases "$REBUILD"

if [ "$BASE_ONLY" -eq 0 ]; then
    step "Что осталось сделать руками на сервере"
    cat <<TXT
  1. Заполнить $REMOTE_ROOT/.env реальными значениями:
       ssh $SSH_USER@$SSH_HOST
       nano $REMOTE_ROOT/.env

     Обязательно (иначе деплой откажется выкладывать — это проверка, а не ошибка):
       KARAOKE_DB_PASSWORD, KARAOKE_S3_SECRET_KEY, KARAOKE_WORKER_TOKEN
                                   openssl rand -hex 32
       KARAOKE_S3_PUBLIC_ENDPOINT  https://s3.<домен стенда>
       KARAOKE_CORS_ORIGINS        https://<домен стенда>
       KARAOKE_ADMIN_EMAIL/_PASSWORD  первый администратор (пароль >= 12 символов)
       KARAOKE_NETWORK_* и KARAOKE_TRUSTED_PROXIES — если 172.30.0.0/24 занята

  2. Подключить сайт в nginx: deploy/nginx/karaoke.conf, подставить имена
     доменов (два: интерфейс и s3) и пути к сертификатам. Деплой nginx не трогает.

  3. Первый деплой:
       .\\deploy\\deploy.cmd       (PowerShell)
       ./deploy/deploy.sh         (Git Bash)
TXT
fi
