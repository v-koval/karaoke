# Дизайн режима «Оригинал без вокала»

> **Статус:** дизайн согласован пользователем по разделам 2026-11-30. Подпроект добавляет вторую фонограмму наряду с текущим синтезом по партитуре; внешние inference API не используются.

## 1. Цель и контекст

Karaoke уже сохраняет четыре Demucs stems (`vocals`, `drums`, `bass`, `other`), но использует их только для распознавания текста и партитуры. Preview и публикация умеют синтезировать accompaniment через FluidSynth; полный оригинал доступен только как справочный preview в редакторе.

Новый режим должен давать фонограмму, максимально сохраняющую оригинальное инструментальное звучание, без зависимости от качества распознанной партитуры. Для этого во время preview/render смешиваются только `drums`, `bass` и `other`; `vocals` полностью исключается.

Под подавлением вокала здесь понимается исключение Demucs `vocals` stem. Остаточный вокал, который сам Demucs ошибочно оставил в других stems, не считается отдельным дефектом pipeline и не обещается отсутствовать на произвольных песнях.

## 2. Принятые продуктовые решения

- Выбор режима доступен в preview и при публикации.
- Каждый опубликованный пакет содержит ровно одну выбранную фонограмму; переключателя внутри готового плеера нет.
- Separated-режим не зависит от непустой/качественной партитуры и не требует SoundFont.
- Текст, таймкоды и явное подтверждение проверки перед публикацией остаются обязательными.
- Партитура остаётся доступной в редакторе и включается в пакет, но её содержимое не влияет на separated audio.
- Последний выбор между `synth` и `demucs_no_vocals` сохраняется локально в браузере оператора. Начальный выбор — `synth`; серверных предпочтений нет.
- Полный оригинал с вокалом остаётся справочным preview и не перезаписывает сохранённый accompaniment mode.
- `vocals.wav` не подмешивается ни целиком, ни частично. Регулятора остаточного вокала нет.
- Смешивание выполняется во время preview/render. Новый pipeline stage и постоянный `no_vocals.wav` working artifact не создаются.

## 3. Не входит в объём

- Переключение фонограммы внутри опубликованного плеера.
- Несколько аудиодорожек в одном пакете или дополнительный accompaniment file.
- Пресеты или свободный регулятор остаточного vocals stem.
- Замена, обучение или улучшение Demucs и изменение модели separation.
- Автоматический fallback между separated и synth.
- Серверное сохранение предпочтений оператора.
- Внешние inference API, публичные пакеты и отправка пользовательских песен внешним сервисам.

## 4. UX и API

### 4.1. Preview

Редактор предоставляет три варианта:

1. **Синтез** — текущий FluidSynth preview.
2. **Оригинал без вокала** — новый separated preview.
3. **Оригинал с вокалом** — текущий signed source URL, только для сравнения.

Первые два варианта используют одинаковый выбранный диапазон и clip-relative clock. Полный оригинал сохраняет текущее absolute-source-time поведение.

`POST /v1/revisions/{id}/previews` получает `accompaniment_mode`: `synth` или `demucs_no_vocals`. Отсутствие поля означает `synth` для обратной совместимости. Для `synth` требуется `soundfont_id`; для separated оно должно отсутствовать.

Последний выбор `synth`/`demucs_no_vocals` хранится в browser-local storage. Если storage недоступен или значение повреждено, используется `synth`; это не блокирует редактор.

### 4.2. Публикация

`POST /v1/revisions/{id}/render` получает тот же mode. Диалог публикации содержит выбор «Синтез» / «Оригинал без вокала».

Для separated:

- SoundFont UI и `soundfont_id` отсутствуют;
- пустая партитура разрешена без дополнительного искусственного требования SoundFont;
- `reviewed=true` остаётся обязательным;
- lyrics, captions, score/MIDI/MusicXML и visualizer включаются как обычно.

Для synth текущие SoundFont, empty-score и review проверки сохраняются.

Повторный render другого режима создаёт отдельный immutable package/version. UI открывает пакет по точному render config hash выбранной конфигурации, а не произвольный последний пакет revision. Package list/detail и плеер показывают только обозначение режима, без audio switcher.

## 5. Source-bound immutable job input

Браузер не передаёт storage keys, asset IDs или stem hashes. API сам разрешает separation по следующим правилам:

1. Revision и live source должны иметь доказуемо одинаковую source identity.
2. Выбирается успешное separation именно этого источника; произвольное последнее separation production недопустимо.
3. Если связь revision/source/separation нельзя доказать существующими или добавленными persisted identities, запрос отклоняется, а не использует более новые stems.
4. В job input сохраняются точные descriptors `drums`, `bass`, `other`: storage key, SHA-256, size и Demucs model. Внутренние working keys не попадают в опубликованный manifest.

Preview input hash включает mode, source identity, все stem descriptors и `mix_version`. Package render config hash дополнительно сохраняет текущие revision/source/metadata/cover/renderer inputs. Для synth по-прежнему включается SoundFont; для separated SoundFont отсутствует.

Активные jobs coalescing и повторный existing-package lookup работают только при совпадении полной конфигурации. Retry использует тот же job row и те же descriptors, даже если позже появилось другое separation. Чтобы использовать новые stems, оператор создаёт новый preview/render request.

## 6. Worker audio pipeline

Worker получает signed GET ровно на три зафиксированных stem object. Это относится и к preview, и к package jobs; широкий доступ ко всему `working/` prefix не добавляется.

Каждый stem проверяется по size и SHA-256 до микширования. Обработка:

```text
drums.wav ──┐
bass.wav ───┼─► float sum, weights 1.0 ─► fixed clipping limiter ─► 44.1 kHz stereo
other.wav ──┘
vocals.wav ───────────────────────────────► не скачивается и не используется
```

- Коэффициенты равны; автоматической loudness normalization, noise gate, makeup gain и подмешивания полного source нет.
- Limiter имеет фиксированный ceiling -1 dBFS и служит только защитой от clipping. Его параметры входят в `mix_version`.
- Preview использует абсолютные offsets источника для трёх stems, затем обрезает/дополняет результат до точного requested range.
- Package обрезает/дополняет результат до точной source duration.
- Выходной PCM имеет 44.1 kHz, stereo и тот же exact-frame contract, что текущий accompaniment.
- FLAC, AAC и `final.mp4` используют один полученный PCM/WAV без дополнительных различий между файлами.
- Для video source по-прежнему берётся только picture; исходная аудиодорожка напрямую не мапится. Для audio source visualizer использует separated accompaniment.
- FluidSynth полностью пропускается в separated mode. Score/MIDI/MusicXML export продолжает выполняться для package.

Существующие separation outputs переиспользуются без повторного Demucs. Изменение алгоритма микширования требует нового `mix_version`, что автоматически меняет job/package identity.

## 7. Package format и persisted model

### 7.1. Общий layout

Оба формата содержат те же 9 files плюс `manifest.json` с прежними paths и MIME types:

- `cover.jpg`;
- `audio/accompaniment.flac`;
- `audio/accompaniment.m4a`;
- `video/final.mp4`;
- `score/score.mid`;
- `score/score.musicxml`;
- `lyrics/cues.vtt`;
- `lyrics/words.json`;
- `visualizer.json`.

`accompaniment.*` и звук `final.mp4` содержат выбранный режим. Дополнительного audio file нет.

### 7.2. Version 1

Format v1 и текущий synth render path не меняются. Старые packages, manifests, hashes и assets остаются byte-identical и playable. Все существующие source-audio exclusion и SoundFont invariants для v1 сохраняются.

### 7.3. Version 2

Separated packages используют `format_version: 2`, поскольку отсутствие обязательного v1 `soundfont` и новая media provenance являются breaking contract change, несмотря на неизменный file set.

V2 manifest закрыт через `additionalProperties: false` и содержит:

- общие package/revision/title/artist/language/duration/files fields;
- `accompaniment.mode = "demucs_no_vocals"`;
- Demucs model и `mix_version`;
- SHA-256 и size трёх исходных stems без внутренних storage keys;
- `renderer_versions`, где FluidSynth не требуется, а FFmpeg/worker/mix provenance обязателен;
- отсутствие top-level `soundfont`.

V1 и v2 проверяются независимыми schema/verifier rules в Go и Python. Publication по-прежнему проверяет manifest, все sizes/hashes/MIMEs, media contract и выполняет verified conditional copies; worker никогда не получает signed PUT на final `packages/` keys.

В БД добавляется `packages.accompaniment_mode`. Существующие rows получают `synth`. `soundfont_id` может быть NULL только для `demucs_no_vocals`; для `synth` он остаётся обязательным. Package API возвращает mode, а `soundfont_id` становится optional только для separated responses.

Плеер и ZIP download поддерживают v1 и v2. Внутри одного пакета нет переключения режима или второй аудиодорожки.

## 8. Ошибки, recovery и безопасность

- Нет доказуемо подходящего separation или source identity конфликтует: HTTP `409 separation_unavailable`, job не создаётся.
- Неизвестный mode, отсутствующий SoundFont для synth или переданный SoundFont для separated: HTTP `400` через существующий validation contract.
- Temporary storage 5xx/timeouts/connection failures: существующие retry rules.
- Missing/corrupt fixed stem input: детерминированная integrity/input failure; retry не переразрешает другой объект.
- Ошибка mix, score export или video encoding: видимый failed job без смены mode.
- Нет автоматического fallback на FluidSynth, полный source или другое separation.
- Отмена и retry не меняют revisions/packages; failed или cancelled render ничего не публикует.
- Package staging и publication остаются job-scoped и immutable. Старые packages не перезаписываются.
- Browser-supplied object keys не принимаются; worker storage allowlist расширяется только перечисленными server-side descriptors.
- Пользовательские песни, названия и отчёты не передаются внешним сервисам; внешнего inference API нет.

## 9. Тестирование и acceptance

### 9.1. Unit и contracts

- FFmpeg mix: равные коэффициенты, отсутствие vocals, limiter, точные duration/sample frames, 44.1 kHz stereo.
- Preview offsets и clip-relative clock; touching range boundaries и padding/trimming.
- Go request validation, source-bound stem resolution, immutable snapshots, config hashes, coalescing, retry и existing-package lookup.
- Worker exact-key authorization и отказ на произвольный working key.
- V1/v2 schema parity, SoundFont conditions, provenance, exact nine files, hashes/sizes, ZIP и publication verification.
- UI preview requests, local preference fallback, conditional SoundFont, empty-score behavior и точный config при открытии package.
- Structured no-fallback errors и отсутствие published assets после failure/cancel.

### 9.2. Real acceptance

1. Существующий synth full-stack и source-audio exclusion acceptance проходит без ослабления; note/program edits по-прежнему слышимо меняют synth audio.
2. Separated preview/package собирается из фактически сохранённых `drums/bass/other` и совпадает с независимым контрольным миксом этих stems.
3. Fixture с известным vocals-only сигналом подтверждает, что vocals stem не попадает в output. Это проверяет pipeline, а не универсальное качество Demucs.
4. Score edits не меняют separated audio при неизменных stems/mix inputs, хотя новая revision по-прежнему создаёт новый package identity.
5. Audio source получает visualizer; video source сохраняет picture без прямого mapping исходного audio.
6. Captions/word highlighting, FLAC/M4A/MP4, H.264+AAC, duration, playback и ZIP проверяются для v2.
7. Chromium проходит separated upload → preview → publication; Firefox и WebKit воспроизводят v2. Существующий synth browser suite также проходит.
8. Полный regression: Go unit/integration, worker fast/real recovery, frontend на Node 22, Docker builds, v1 synth и v2 separated packages.

Acceptance использует локальные fixtures и isolated publication. Пользовательские песни и публичные A/B packages не требуются.
