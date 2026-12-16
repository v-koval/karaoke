# Базовый образ API на стенде. Собирается на сервере (deploy/lib.sh, build_base)
# только когда меняется этот файл: тег — хеш содержимого, karaoke-api-base:<хеш>.
#
# Здесь всё, что требует сети: образ alpine и пакеты apk. Образ релиза
# (api.Dockerfile) добавляет к нему только COPY — сборка релиза идёт секунды и
# в сеть не ходит.
#
#   ca-certificates — TLS наружу: LRCLIB, MusicBrainz/Deezer/Openverse (поиск
#                     текста и фона) и S3/БД по TLS, если их вынесут;
#   curl            — HEALTHCHECK образа и проверки контуров в release.sh.
#
# Версия alpine и её digest совпадают с deploy/api.Dockerfile (см.
# docs/operations.md, «Image pins»): расхождение базы между образом
# разработки и стендом даёт «у меня работает» ровно там, где отличается версия.

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab

RUN apk add --no-cache ca-certificates curl \
    && mkdir -p /app/web
WORKDIR /app
