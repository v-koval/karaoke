# Образ релиза API на стенде. Бинарник и собранный интерфейс (web/dist) уже
# готовы на машине разработчика (deploy/deploy.sh); здесь только раскладка по
# каталогам. Ни Go, ни Node, ни сети сборка не требует.
#
# Файл едет на сервер внутри пакета релиза и поэтому всегда соответствует коду
# этого релиза. Раскладка и переменные совпадают с deploy/api.Dockerfile.

ARG API_BASE=karaoke-api-base:no-build-arg
FROM ${API_BASE}

COPY api /usr/local/bin/api
COPY web/dist /app/web/dist
COPY RELEASE /app/RELEASE

# Файлы приходят из tar-архива с правами сборочной машины (на Windows — без
# бита исполнения); процесс работает под nobody, поэтому права задаются явно.
RUN chmod 0755 /usr/local/bin/api \
    && chmod -R a+rX /app

WORKDIR /app
ENV WEB_DIST=/app/web/dist \
    LISTEN_ADDRESS=:8080
USER nobody
EXPOSE 8080

# /healthz отвечает только после миграций goose (они идут в main до запуска
# слушателя), так что healthy — это уже применённая схема. Недоступная база
# даёт падение процесса, которое release.sh ловит по счётчику перезапусков.
HEALTHCHECK --interval=5s --timeout=3s --start-period=30s --retries=12 \
    CMD curl -fsS -o /dev/null http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/api"]
