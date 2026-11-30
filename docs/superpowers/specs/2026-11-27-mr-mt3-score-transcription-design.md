# MR-MT3 Score Transcription Design

> **Статус:** дизайн согласован пользователем 2026-11-27. Это экспериментальный model-first подпроект существующего CPU karaoke pipeline.

## 1. Цель и контекст

Улучшить автоматическую партитуру для типичных поп/рок-миксов с вокалом, басом, ударными, гитарами и клавишными. Основной кандидат — MR-MT3 через локальный inference-слой `mt3-infer`; текущий Basic Pitch pipeline остаётся воспроизводимым baseline и fallback только при явном выборе конфигурации, не автоматически при ошибке.

Текущие ограничения подтверждены кодом:

- Demucs создаёт четыре stems: vocals, drums, bass и other.
- Basic Pitch запускается через CLI с одинаковыми параметрами для bass, other и vocals.
- Все drum onsets становятся GM kick 36.
- Все инструменты `other` объединяются в одну дорожку.
- Темп оценивается один для всего микса через librosa.

Whisper в этом подпроекте не меняется: он относится к тексту, а не к нотам.

## 2. Принятые продуктовые решения

- Фокус: поп/рок-миксы, а не все жанры одновременно.
- Качество важнее скорости; время и память измеряются, но жёсткий CPU-бюджет не устанавливается.
- Оценка: точные синтетические ground-truth метрики и локальное A/B-сравнение на песнях пользователя.
- Новая модель сначала включается явной настройкой и становится моделью по умолчанию только после выполнения критериев раздела 10.
- Внешние inference API, GPU, обучение и fine-tuning не используются.
- Обязательный редактор оператора остаётся частью продукта; полностью автоматическая точность не обещается.

## 3. Не входит в объём

- Обучение или fine-tuning MR-MT3.
- Замена Demucs, Whisper, tempo map и алгоритмов очистки нот в том же изменении.
- Публичный каталог, party sessions и другие последующие подпроекты.
- Изменение package format или опубликованных пакетов.
- Автоматический скрытый fallback с `mr_mt3` на `basic_pitch`.
- Интеграция YourMT3 до разрешения противоречивых сведений о лицензии кода и checkpoints.
- Специализированный piano-only decoder как основная модель полного микса.

## 4. Архитектура

```text
working.wav ──► MR-MT3 ──► multi-instrument MIDI ──► model draft mapper ──┐
                                                                         ├─► canonical score draft
vocals stem ──► Basic Pitch ──► muted Vocal melody reference ────────────┘

working.wav ──► существующая оценка одного темпа через librosa ────────────┘
```

MR-MT3 получает полный `working.wav`, чтобы использовать multi-instrument возможности модели и уменьшать instrument leakage. При выборе `mr_mt3` её ноты заменяют текущие Basic Pitch bass/other и librosa-only drum draft. Demucs остаётся необходимым для Whisper и muted Vocal reference; Basic Pitch продолжает обрабатывать только vocals stem.

Исходный MIDI MR-MT3 сохраняется как immutable working artifact. Он нужен для диагностики mapping и повторной оценки, но не попадает в опубликованный пакет.

Canonical score, revisions, preview и package publication используют существующие контракты. Миграция БД и изменение package manifest не требуются.

## 5. Компоненты

### 5.1. `worker/karaoke_worker/adapters/mr_mt3.py`

Узкий адаптер с входом `working.wav`, выходом локального MIDI и структурированными метаданными.

Обязанности:

- запуск inference в отдельном bounded subprocess;
- принудительный CPU device;
- фиксированные model ID и checkpoint, без произвольного URL из job parameters;
- проверка checkpoint SHA-256 до inference;
- использование существующего `model-cache` Docker volume;
- timeout, cancellation и отсутствие частичного результата;
- возврат model/package versions, checkpoint hash и параметров запуска;
- преобразование ошибок в существующие `StageError` коды.

Checkpoint скачивается только из зафиксированного источника и хранится под content-derived ключом кеша. Веса не коммитятся и не передаются внешним сервисам, кроме первоначального скачивания из официального источника.

### 5.2. `worker/karaoke_worker/score/model_draft.py`

Преобразует multi-instrument MIDI в canonical score.

Правила:

1. Source instruments стабильно сортируются по `(channel, program, original_index)`.
2. Все percussion-инструменты на channel 9 объединяются в одну дорожку `Drums` с `kind=drums`, `channel=9`, `program=0`.
3. GM-семейство определяется как `program // 8`: Piano, Chromatic Percussion, Organ, Guitar, Bass, Strings, Ensemble, Brass, Reed, Pipe, Synth Lead, Synth Pad, Synth Effects, Ethnic, Percussive, Sound Effects. Валидные неизвестные программы `0..127` сохраняются.
4. Если pitched source instruments не больше 15, каждый становится отдельной дорожкой с сохранением GM program и стандартного GM-имени.
5. Если их больше 15, все сначала группируются по GM-семейству с program первой дорожки группы. Если получилось более 15 семейств, первые 14 сохраняются, а остальные объединяются в дорожку `Other` с `program=0`. Во всех случаях добавляется `instrument_tracks_merged`; ноты не удаляются.
6. Для audible pitched tracks используются каналы `0..8,10..15`. Muted Vocal reference не участвует в MIDI-рендере и сохраняет существующий reference channel.
7. Ноты сортируются по `(start_ms, pitch, duration_ms, velocity)`. IDs создаются из input hash, model ID, checkpoint hash, track identity и позиции ноты.
8. Pitch, start/end и velocity проходят те же строгие правила границ, что текущий Basic Pitch draft. Нечестно испорченные ноты отклоняются с warning; исправимые границы clamp-ятся.
9. Muted Vocal reference добавляется из существующего Basic Pitch vocals transcription и не экспортируется в звук.
10. Текущая одна tempo-оценка librosa сохраняется без изменений.

### 5.3. `worker/karaoke_worker/score/evaluation.py`

Содержит чистые функции сопоставления эталонных и распознанных нот и агрегирования отчёта.

### 5.4. `scripts/evaluate_score_models.py`

Локальный CLI без PostgreSQL и публикации:

1. создаёт эталонный MIDI и синтезирует микс через FluidSynth;
2. запускает baseline и candidate на одном входе;
3. сохраняет source MIDI, model MIDI, canonical score и JSON/Markdown-отчёты;
4. обрабатывает локальные песни пользователя без отправки внешним сервисам;
5. пишет результаты только в игнорируемую `.data/score-evaluation/`.

## 6. Конфигурация и воспроизводимость

Go API получает настройку:

```dotenv
SCORE_TRANSCRIBER=basic_pitch
# или
SCORE_TRANSCRIBER=mr_mt3
```

Начальное значение — `basic_pitch`. API принимает только два значения. Настройка копируется в существующие ingest job parameters, поэтому новые задания фиксируют выбранную модель, а старые не меняются.

Worker отдаёт приоритет параметру задания перед deployment default. В stage output записываются:

- `score_transcriber`;
- model/package versions;
- checkpoint SHA-256 для MR-MT3;
- mapping/builder version;
- note/track counts и warnings;
- elapsed time и доступные resource metrics.

Stage reuse учитывает все эти входы. Результат одной модели или checkpoint нельзя переиспользовать для другой конфигурации.

Если Python-зависимости MR-MT3 несовместимы с TensorFlow/Basic Pitch, worker image содержит отдельный locked venv и адаптер вызывает его Python subprocess. Это не меняет Go API и формат артефактов.

## 7. Синтетическая оценка

Фикстуры создаются из известной партитуры и содержат bass, drums, guitar и keyboard, включая аккорды, синкопы, повторные атаки и перекрытия инструментальных диапазонов. FluidSynth создаёт входной микс из эталонного MIDI. Коммерческие песни и чужие эталонные MIDI в репозиторий не добавляются.

Метрики:

- **Primary:** onset note precision/recall/F1 с точным pitch и абсолютной ошибкой onset не более 50 мс.
- **Secondary:** onset+offset F1; offset совпадает при абсолютной ошибке не более `max(100 мс, 20% эталонной длительности)`.
- Число пропущенных, лишних и октавных ошибок. Октавная ошибка — matched по времени кандидат с pitch, отличающимся на 12 или кратное 12, учитывается отдельно и не засчитывается как exact-pitch TP.
- Отдельные метрики для Bass (GM 32–39), Drums (channel 9), Guitar (GM 24–31), Keyboard (GM 0–7) и Other.
- Wall time и peak RSS там, где платформа предоставляет надёжное измерение.

Одна эталонная нота сопоставляется не более чем с одной кандидатской и наоборот. Primary matching выполняется в два прохода: сначала one-to-one только для exact-pitch пар внутри 50 мс, затем октавные ошибки диагностируются среди оставшихся нот отдельным one-to-one проходом и не попадают в TP. Onset+offset matching выполняется отдельно с обоими ограничениями. Внутри каждого прохода пары сортируются по абсолютной onset-ошибке, затем по pitch, start, duration и stable ID обеих нот. Метрики считаются per fixture и micro/macro aggregate. Для семейства без эталонных нот recall/F1 не определены, но FP выводятся и входят в global micro; такое семейство исключается только из per-family gate. Это инженерные регрессионные метрики, не универсальный порог для всех жанров.

## 8. Оценка на песнях пользователя

Тот же runner обрабатывает локально предоставленные песни обеими моделями. На одинаковых фрагментах сравниваются:

- пропущенные и ложные ноты;
- октавные ошибки баса;
- наличие и различимость kick/snare/hi-hat;
- принадлежность нот правильному инструменту;
- субъективное качество FluidSynth preview.

Полная ручная разметка не требуется. Песни, названия и отчёты с пользовательскими данными не коммитятся и не отправляются внешним сервисам. Публичные пакеты для A/B-сравнения не создаются.

## 9. Ошибки и recovery

- Модель или обязательная dependency отсутствует: детерминированный `tool_unavailable`/`model_unavailable`, без retry и без скрытого fallback.
- Checkpoint отсутствует и скачивается из сети: существующие retryable network rules; повреждённый checkpoint не используется.
- SHA-256 не совпал: детерминированная `model_integrity` ошибка; повторная загрузка разрешена только после удаления повреждённого cache entry самим адаптером.
- Timeout/cancel: subprocess и его дети останавливаются существующим bounded runner; частичный MIDI не принимается.
- Нечитаемый или некорректный MIDI: `invalid_output` без retry.
- Mapping warning не скрывается и попадает в job output/UI.
- Любая ошибка MR-MT3 оставляет production failed. Явный retry повторяет ту же зафиксированную model/checkpoint конфигурацию; Basic Pitch автоматически не подставляется. Изменение deployment default не переписывает старые задания: для другой модели создаётся новый pipeline по существующему правилу повторной загрузки источника.

## 10. Критерий включения по умолчанию

MR-MT3 становится deployment default только при одновременном выполнении условий:

1. Micro onset-F1 на синтетическом наборе улучшается минимум на **5 процентных пунктов** относительно Basic Pitch baseline.
2. Ни одно из семейств Bass, Drums, Guitar, Keyboard и Other не теряет более **2 процентных пунктов** onset-F1; изменение ровно **-2 пункта** допустимо. Семейства без эталонных нот пропускаются. Если baseline F1 не определена, а candidate F1 определена и положительна, это newly covered improvement (`improved_coverage`): регрессии нет, но delta остаётся `None`. Любое другое сравнение с неопределённой F1 в применимом семействе закрывает gate (fail closed). Неопределённые значения никогда не приводятся к нулю.
3. Ручное A/B на песнях пользователя подтверждает преимущество и не выявляет системных ошибок instrument mapping.
4. Лицензии inference-кода и конкретного checkpoint проверены и записаны в `docs/model-licenses.md`.
5. Linux CPU worker image воспроизводимо собирается из lockfiles.
6. Real slow candidate test и существующие recovery/package regression tests проходят.

Если хотя бы одно условие не выполнено, адаптер может остаться в репозитории как экспериментальный, но default остаётся `basic_pitch`, а причина фиксируется в документации.

## 11. Тестирование

### Unit

- CPU command construction и отсутствие shell.
- Checkpoint verification, cache reuse и integrity errors.
- Timeout, cancel и invalid MIDI.
- Instrument ordering, GM naming, drums merge и channel assignment.
- Схлопывание более 15 pitched instruments без потери нот.
- Детерминированные track/note IDs и отсутствие collision между моделями.
- Exact matching на границе 50 мс, one-to-one matching, duplicates, octave errors и offset tolerance.
- Выбор модели и различие stage reuse по model/checkpoint.

### Real slow

- MR-MT3 inference на CPU в Linux worker.
- Baseline и candidate на одних синтетических fixtures с сохранением отчёта.
- Полный candidate pipeline: upload → needs_editing → preview → publication.
- Проверка package manifest, hashes, MIDI и отсутствия исходной аудиодорожки в `final.mp4`.

### Регрессии

- Все существующие Go, Python и frontend tests.
- Real recovery и publication tests.
- Browser acceptance. Если MR-MT3 становится default, полный browser pipeline запускается также с ней.

## 12. Этапы внедрения

1. Compatibility spike: `mt3-infer`, MR-MT3 checkpoint, CPU inference, dependency graph и лицензии.
2. Baseline evaluation: fixtures, metrics и отчёт до интеграции candidate.
3. MR-MT3 adapter: cache, inference, timeout/cancel, raw MIDI.
4. Score mapping: instruments, Vocal reference, IDs, warnings и metadata.
5. Full-stack integration: job parameters, stage reuse, preview и publication.
6. A/B acceptance: синтетика, пользовательские песни, время/память и решение о default.
7. Документация: настройка, лицензии, model cache, ограничения и откат.

Каждый этап добавляет тесты до реализации и сохраняет работоспособность baseline.

## 13. Приёмка подпроекта

- Обе модели можно выбрать через зафиксированную конфигурацию новых заданий.
- MR-MT3 формирует canonical multi-instrument score и валидные MIDI/MusicXML.
- Результат содержит model/checkpoint provenance и проходит stage recovery.
- Синтетический отчёт воспроизводится локальной командой.
- Пользовательские песни можно сравнить без внешних сервисов и публикации.
- Default изменяется только по правилам раздела 10.
- Package format и старые пакеты не изменяются.

## 14. Источники модели

- MR-MT3: https://github.com/gudgud96/MR-MT3
- Inference toolkit: https://github.com/openmirlab/mt3-infer
- Official MT3: https://github.com/magenta/mt3
- YourMT3, отложен до проверки лицензий: https://github.com/mimbres/YourMT3
- Piano-only alternative, не основной кандидат: https://github.com/qiuqiangkong/piano_transcription_inference

Перед реализацией фиксируются точные commit/version, LICENSE файлы и условия конкретных checkpoint-файлов. Поисковые сводки не считаются достаточным доказательством лицензии.
