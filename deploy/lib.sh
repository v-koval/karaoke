#!/usr/bin/env bash
# Общие функции локальных скриптов деплоя Karaoke. Отдельно не запускается.
#
# Устройство повторяет деплой Debion (../Debion/deploy): то же deploy.conf, те
# же обёртки .cmd, тот же порядок «собрать у себя — передать одним потоком —
# собрать тонкий образ на сервере — переключить тег — проверить — откатить».

# shellcheck disable=SC2034
DEPLOY_LIB_LOADED=1

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEPLOY_DIR="$REPO_ROOT/deploy"
STAND_DIR="$DEPLOY_DIR/stand"

# Значения по умолчанию перекрываются файлом deploy/deploy.conf.
SSH_HOST=""
SSH_USER="deploy"
SSH_PORT="22"
SSH_KEY=""
# SSH_BIN — какой ssh использовать. Пусто означает выбор автоматически:
# см. select_ssh.
SSH_BIN=""
REMOTE_ROOT="/opt/karaoke"
TARGET_ARCH="amd64"
KEEP_RELEASES="5"
KEEP_BACKUPS="10"
HEALTH_TIMEOUT="180"

say()  { printf '%s\n' "$*"; }
step() { printf '\n== %s\n' "$*"; }
warn() { printf 'ВНИМАНИЕ: %s\n' "$*" >&2; }
fail() { printf 'ОШИБКА: %s\n' "$*" >&2; exit 1; }

# CONFIG_KEYS — допустимые ключи deploy.conf. Ключ вне списка означает опечатку,
# и молча работать со значением по умолчанию хуже, чем сказать об этом.
CONFIG_KEYS="SSH_HOST SSH_USER SSH_PORT SSH_KEY SSH_BIN REMOTE_ROOT TARGET_ARCH KEEP_RELEASES KEEP_BACKUPS HEALTH_TIMEOUT"

# load_config читает deploy/deploy.conf и проверяет обязательные значения.
#
# Файл разбирается построчно, а не выполняется через source: редактор Windows
# добавляет метку порядка байт (BOM) и CRLF, а настройки не должны иметь
# возможности выполнить произвольную команду.
load_config() {
    local conf="$DEPLOY_DIR/deploy.conf"
    [ -f "$conf" ] || fail "нет $conf — скопируйте deploy/deploy.conf.example и заполните"

    local line key value lineno=0
    while IFS= read -r line || [ -n "$line" ]; do
        lineno=$((lineno + 1))
        [ "$lineno" -eq 1 ] && line="${line#$'\xef\xbb\xbf'}"
        line="${line%$'\r'}"
        line="${line#"${line%%[![:space:]]*}"}"
        line="${line%"${line##*[![:space:]]}"}"
        [ -z "$line" ] && continue
        case "$line" in \#*) continue ;; esac

        case "$line" in
            *=*) key="${line%%=*}"; value="${line#*=}" ;;
            *) fail "$conf строка $lineno: ожидалась запись вида КЛЮЧ=значение" ;;
        esac
        key="${key%"${key##*[![:space:]]}"}"
        value="${value#"${value%%[![:space:]]*}"}"
        case "$value" in
            \"*\") value="${value#\"}"; value="${value%\"}" ;;
            "'"*"'") value="${value#\'}"; value="${value%\'}" ;;
        esac

        case " $CONFIG_KEYS " in
            *" $key "*) printf -v "$key" '%s' "$value" ;;
            *) fail "$conf строка $lineno: неизвестный ключ $key (допустимы: $CONFIG_KEYS)" ;;
        esac
    done < "$conf"

    [ -n "$SSH_HOST" ] || fail "в deploy.conf не задан SSH_HOST"
    case "$TARGET_ARCH" in
        amd64) : ;;
        # Воркер ставит PyTorch с индекса CPU-колёс для x86_64 (worker/uv.lock),
        # и TensorFlow 2.14 для Basic Pitch под arm64 Linux колёс не имеет.
        arm64) fail "TARGET_ARCH=arm64 не поддерживается: образ воркера (PyTorch CPU, TensorFlow) собирается только под amd64" ;;
        *) fail "TARGET_ARCH должен быть amd64, получено: $TARGET_ARCH" ;;
    esac
    case "$REMOTE_ROOT" in
        /*/*) : ;;
        *) fail "REMOTE_ROOT должен быть абсолютным путём глубже одного уровня, получено: $REMOTE_ROOT" ;;
    esac
    case "$HEALTH_TIMEOUT" in
        ''|*[!0-9]*) fail "HEALTH_TIMEOUT должен быть числом секунд, получено: $HEALTH_TIMEOUT" ;;
    esac
    if [ -n "$SSH_KEY" ]; then
        [ -f "$(to_posix_path "$SSH_KEY")" ] || fail "файл ключа не найден: $SSH_KEY"
    fi
    select_ssh
}

# WIN_OPENSSH — путь к клиенту OpenSSH, входящему в состав Windows.
WIN_OPENSSH="/c/Windows/System32/OpenSSH"

# SSH_KEY_PATH — путь к ключу в том виде, который понимает выбранная реализация
# (POSIX для сборки MSYS, путь Windows для нативного клиента). Заполняет select_ssh.
SSH_KEY_PATH=""

to_native_path() {
    if command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s' "$1"; fi
}
to_posix_path() {
    if command -v cygpath >/dev/null 2>&1; then cygpath -u "$1"; else printf '%s' "$1"; fi
}

# select_ssh выбирает реализацию ssh, способную прочитать заданный ключ.
#
# ssh из Git for Windows собран с OpenSSL 3 и отвергает часть рабочих RSA-ключей
# («error in libcrypto»); клиент из состава Windows (LibreSSL) их читает.
# Реализация выбирается по факту: та, чей ssh-keygen действительно открывает ключ.
select_ssh() {
    if [ -n "$SSH_BIN" ]; then
        command -v "$SSH_BIN" >/dev/null 2>&1 || fail "SSH_BIN=$SSH_BIN не найден"
        [ -n "$SSH_KEY" ] && SSH_KEY_PATH="$(ssh_key_for "$SSH_BIN")"
        return 0
    fi

    if [ -z "$SSH_KEY" ]; then
        SSH_BIN="$(command -v ssh)" || fail "не найден ssh"
        return 0
    fi

    local candidate keygen keypath
    for candidate in "$(command -v ssh 2>/dev/null)" "$WIN_OPENSSH/ssh.exe"; do
        [ -n "$candidate" ] && [ -x "$candidate" ] || continue
        keygen="$(dirname "$candidate")/ssh-keygen"
        [ -x "$keygen" ] || keygen="$(dirname "$candidate")/ssh-keygen.exe"
        [ -x "$keygen" ] || continue
        keypath="$(ssh_key_for "$candidate")"
        if "$keygen" -y -f "$keypath" >/dev/null 2>&1; then
            SSH_BIN="$candidate"
            SSH_KEY_PATH="$keypath"
            [ "$candidate" = "$WIN_OPENSSH/ssh.exe" ] && say \
                "Используется ssh из состава Windows: ssh из Git Bash не читает этот ключ (OpenSSL 3 строже к RSA)."
            return 0
        fi
    done

    fail "ни одна из доступных реализаций ssh не может прочитать ключ $SSH_KEY.
  Проверьте путь и формат ключа:
    ssh-keygen -y -f '$SSH_KEY'
  Если ключ рабочий, укажите клиент в deploy.conf: SSH_BIN=$WIN_OPENSSH/ssh.exe"
}

ssh_key_for() {
    case "$1" in
        /c/Windows/*|/C/Windows/*) to_native_path "$SSH_KEY" ;;
        *) to_posix_path "$SSH_KEY" ;;
    esac
}

# ssh_opts собирает параметры ssh. ServerAliveInterval нужен сборке базового
# образа воркера: она идёт минутами без вывода, и NAT по дороге иначе рвёт
# «молчащее» соединение.
ssh_opts() {
    local opts=(-p "$SSH_PORT" -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=30 -o ServerAliveCountMax=6)
    [ -n "$SSH_KEY_PATH" ] && opts+=(-i "$SSH_KEY_PATH")
    printf '%s\n' "${opts[@]}"
}

# rsh выполняет команду на сервере через bash в строгом режиме. Скрипт идёт на
# стандартный ввод, а не в аргументах: так не нужно экранировать кавычки дважды.
rsh() {
    local script="$1" opts
    mapfile -t opts < <(ssh_opts)
    printf '%s' "$script" | "$SSH_BIN" "${opts[@]}" "$SSH_USER@$SSH_HOST" "bash -euo pipefail -s"
}

# send_stdin передаёт на сервер стандартный ввод и выполняет там команду.
send_stdin() {
    local remote_command="$1" opts
    mapfile -t opts < <(ssh_opts)
    "$SSH_BIN" "${opts[@]}" "$SSH_USER@$SSH_HOST" "$remote_command"
}

# send_file передаёт файл потоком (rsync может отсутствовать, а scp с путями
# Windows ведёт себя непредсказуемо).
send_file() {
    send_stdin "cat > '$2'" < "$1"
}

require_tools() {
    local missing=() tool
    for tool in "$@"; do
        command -v "$tool" >/dev/null 2>&1 || missing+=("$tool")
    done
    [ ${#missing[@]} -eq 0 ] || fail "на машине разработчика нет: ${missing[*]}"
}

sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    else
        openssl dgst -sha256 "$1" | awk '{print $NF}'
    fi
}

# build_origin задаёт RELEASE_ID, COMMIT, DIRTY и DIRTY_NOTE: время сборки и
# короткий хеш коммита, с признаком -dirty при незакоммиченных правках.
build_origin() {
    local stamp
    stamp="$(date -u +%Y%m%d-%H%M%S)"
    if git -C "$REPO_ROOT" rev-parse --git-dir >/dev/null 2>&1; then
        COMMIT="$(git -C "$REPO_ROOT" rev-parse --short=12 HEAD)"
        if [ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]; then
            DIRTY="-dirty"; DIRTY_NOTE="в рабочем дереве есть незакоммиченные изменения"
        else
            DIRTY=""; DIRTY_NOTE="рабочее дерево чистое"
        fi
    else
        COMMIT="no-git"; DIRTY=""; DIRTY_NOTE="каталог не под управлением git"
    fi
    RELEASE_ID="${stamp}-${COMMIT}${DIRTY}"
}

# --- Базовые образы ------------------------------------------------------------
#
# Всё, что требует сети (apk, apt, PyPI, индекс PyTorch, GitHub для mt3-infer),
# живёт в базовых образах. Образ релиза к ним добавляет только COPY и проверки,
# поэтому выкладка идёт без сети и за секунды-минуты.
#
# Тег базового образа — хеш его входов, а не номер версии, который надо не
# забыть поднять: правка worker/uv.lock даёт новый тег, deploy.sh видит, что
# такого образа на сервере нет, и собирает его сам перед выкладкой.

# base_tags задаёт API_BASE и WORKER_BASE по содержимому входов (CR снимаются:
# одинаковые файлы с LF и CRLF дают один тег).
base_tags() {
    API_BASE="karaoke-api-base:$(hash_inputs "deploy/stand/api-base.Dockerfile")"
    WORKER_BASE="karaoke-worker-base:$(hash_inputs \
        "deploy/stand/worker-base.Dockerfile" "worker/pyproject.toml" "worker/uv.lock")"
}

hash_inputs() {
    local f
    {
        for f in "$@"; do
            [ -f "$REPO_ROOT/$f" ] || fail "нет $f"
            printf '%s\n' "$f"
            tr -d '\r' < "$REPO_ROOT/$f"
        done
    } | sha256sum | cut -c1-12
}

# missing_bases печатает через пробел базовые образы, которых нет на сервере.
missing_bases() {
    rsh "
for t in '$API_BASE' '$WORKER_BASE'; do
    docker image inspect \"\$t\" >/dev/null 2>&1 || printf '%s ' \"\$t\"
done
"
}

# build_base собирает на сервере базовый образ $1 (api|worker). Контекст —
# только Dockerfile и нужные ему файлы: ни .env, ни дампы базы из каталога
# стенда в демон docker не уходят.
build_base() {
    local kind="$1" tag ctx
    ctx="$(mktemp -d)"
    case "$kind" in
        api)
            tag="$API_BASE"
            tr -d '\r' < "$STAND_DIR/api-base.Dockerfile" > "$ctx/Dockerfile"
            ;;
        worker)
            tag="$WORKER_BASE"
            tr -d '\r' < "$STAND_DIR/worker-base.Dockerfile" > "$ctx/Dockerfile"
            tr -d '\r' < "$REPO_ROOT/worker/pyproject.toml" > "$ctx/pyproject.toml"
            tr -d '\r' < "$REPO_ROOT/worker/uv.lock" > "$ctx/uv.lock"
            ;;
        *) fail "неизвестный базовый образ: $kind" ;;
    esac

    local remote_ctx="$REMOTE_ROOT/incoming/base-$kind-${tag##*:}"
    say "  сборка $tag на сервере"
    [ "$kind" = worker ] && say "  (PyTorch, TensorFlow, Demucs и остальное из worker/uv.lock: 10–30 минут и ~6 ГБ, нужен интернет)"
    tar -C "$ctx" -czf - . | send_stdin "rm -rf '$remote_ctx' && mkdir -p '$remote_ctx' && tar -xmzf - -C '$remote_ctx'"
    rm -rf "$ctx"

    rsh "
log='$REMOTE_ROOT/logs/base-$kind.log'
started=\$(date +%s)
rc=0
docker build --pull -t '$tag' '$remote_ctx' >\"\$log\" 2>&1 || rc=\$?
rm -rf '$remote_ctx'
if [ \"\$rc\" -ne 0 ]; then
    echo 'сборка базового образа не удалась, хвост журнала:' >&2
    tail -n 40 \"\$log\" >&2
    exit 1
fi
echo \"  собран за \$(( (\$(date +%s) - started) / 60 )) мин: \$(docker image inspect '$tag' --format '{{.Id}}' | cut -c8-19)\"
"
}

# ensure_bases собирает недостающие базовые образы (или все, если $1 = force).
ensure_bases() {
    local force="${1:-}" missing kind tag
    base_tags
    if [ "$force" = force ]; then
        missing="$API_BASE $WORKER_BASE"
    else
        missing="$(missing_bases)"
    fi
    if [ -z "${missing// /}" ]; then
        say "  на месте: $API_BASE, $WORKER_BASE"
        return 0
    fi
    for kind in api worker; do
        if [ "$kind" = api ]; then tag="$API_BASE"; else tag="$WORKER_BASE"; fi
        case " $missing " in *" $tag "*) build_base "$kind" ;; esac
    done
}

# --- Сервер ------------------------------------------------------------------

# LOCK_BUSY — что сказать, если блокировку деплоя не удалось взять за 10 минут.
LOCK_BUSY="идёт другой деплой или откат больше 10 минут — попробуйте позже"

# check_remote_basics проверяет на сервере инструменты и архитектуру.
check_remote_basics() {
    rsh "
missing=''
for tool in flock docker xz tar gzip; do
    command -v \"\$tool\" >/dev/null 2>&1 || missing=\"\$missing \$tool\"
done
[ -z \"\$missing\" ] || { echo \"на сервере нет:\$missing\" >&2; exit 1; }
docker compose version >/dev/null 2>&1 || { echo 'на сервере нет docker compose v2' >&2; exit 1; }
remote_arch=\$(uname -m)
[ \"\$remote_arch\" = x86_64 ] || { echo \"архитектура сервера \$remote_arch, а образ воркера собирается только под x86_64\" >&2; exit 1; }
"
}

# send_verified передаёт архив $1 на сервер в $2 и проверяет sha256 ($3);
# файл появляется под именем без .part только после проверки.
send_verified() {
    local archive="$1" remote="$2" sha="$3"
    send_file "$archive" "$remote.part"
    rsh "
actual=\$(sha256sum '$remote.part' | awk '{print \$1}')
if [ \"\$actual\" != '$sha' ]; then
    rm -f '$remote.part'
    echo \"пакет доехал повреждённым (ожидалось $sha, получено \$actual)\" >&2
    exit 1
fi
mv '$remote.part' '$remote'
echo '  контрольная сумма совпала'
"
}

# make_archive упаковывает каталог $1 в $2 (.tar.xz). Архив детерминированный:
# одинаковое содержимое даёт одинаковый файл.
make_archive() {
    local src="$1" out="$2"
    tar --sort=name --owner=0 --group=0 --numeric-owner --mtime='@0' \
        -C "$src" -cf - . | xz -T1 --lzma2=preset=6 > "$out" \
        || fail "не удалось упаковать $src"
}
