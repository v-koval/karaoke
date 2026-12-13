# Score model evaluation and rollout decision

## Decision

**The deployment default remains `basic_pitch`.** MR-MT3 remains available only
as the experimental `mr_mt3` selection. No configuration default was changed.
The synthetic global-improvement gate passed, but the per-family gate failed
and manual user-song A/B was not performed. All six gates must pass together;
synthetic scores alone cannot promote the candidate.

This run used no user songs, no user-song names or observations, no public
packages, and no external inference API. In particular,
`manual_ab_confirmed=False` and `user_song_count=0`.

## Reproduce the synthetic run

An offline run needs all of these local prerequisites; a fresh cache containing
only MR-MT3 is insufficient because every fixture is separated by Demucs
before either score model runs:

- The verified SoundFont, visible below the repository's ignored `.data/`
  directory. This run used SHA-256
  `74594e8f4250680adf590507a306655a299935343583256f3b722c48a1bc1cb0`.
- A model cache with Demucs `htdemucs` already downloaded under `HF_HOME`
  (`/models/hf` in the worker), **and** the pinned MR-MT3 checkpoint at
  `/models/mr-mt3/b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f/mt3.pth`
  with that exact SHA-256.
- The locked Linux CPU worker image. No SoundFont or checkpoint is stored in
  git.

While networking is allowed, populate both model caches with the Demucs and
MR-MT3 prefetch commands in [Operations: Model cache](operations.md#model-cache).
Only then use the offline invocation below.

This is the literal Task14 evidence-run container invocation on the Windows
Git Bash host, formatted with shell continuations. The repository bind makes
both the source and SoundFont visible under `/src`; the named cache volume
already contained htdemucs and the pinned checkpoint. `UV_NO_SYNC=1` kept the
already locked image environment unchanged:

```sh
MSYS_NO_PATHCONV=1 docker run --rm --name karaoke-t14-eval --network none \
  -v 'D:/Project/Karaoke:/src' \
  -v karaoke-t13-mrmt3-20261128_model-cache:/models \
  -e KARAOKE_EVAL_SOUNDFONT=/src/.data/score-evaluation/soundfont/FluidR3_GM.sf2 \
  -e KARAOKE_MR_MT3_CACHE_DIR=/models/mr-mt3 \
  -e HF_HUB_OFFLINE=1 \
  -e UV_NO_SYNC=1 \
  karaoke-t13-worker:local sh -lc \
  'cd /src && uv run --locked --directory worker python ../scripts/evaluate_score_models.py --soundfont "$KARAOKE_EVAL_SOUNDFONT" --models basic_pitch mr_mt3'
```

No `--entrypoint` override was used: the image had no custom entrypoint, and
`sh -lc` replaced its default CMD. `cd /src` selected the working directory.
For another host, substitute its repository path, populated cache volume and
locally built worker image; retain the mounts, offline environment and inner
evaluator command. Both `pop_backbeat` and `overlapping_ranges` were processed
by both models with no hidden Basic Pitch fallback.

Reports are local and ignored by git:

- `.data/score-evaluation/20261129T214047Z/report.json`
- `.data/score-evaluation/20261129T214047Z/report.md`
- `.data/score-evaluation/task14-cli.log`

A new run creates a new timestamped directory under `.data/score-evaluation/`
and never overwrites an earlier report. The JSON report contains every
per-case, global and family onset/onset+offset metric, micro and macro values,
counts and resources; the Markdown report is self-contained.

For a later manual A/B, repeat `--song "$KARAOKE_EVAL_SONG"` for each locally
supplied song. Keep all checklist observations in that run's ignored output
directory. Do not commit song paths, names or observations, and do not publish
packages. Manual comparison must cover missing/extra notes, bass octaves,
kick/snare/hi-hat, instrument assignment and FluidSynth preview on identical
fragments. Until that comparison confirms an advantage and no systematic
instrument-mapping errors, `manual_ab_confirmed` remains false.

## Metric definitions and tolerances

- **Onset match:** exact MIDI pitch and an absolute onset difference of at
  most **50 ms**. Candidate pairs are greedily matched one-to-one in
  deterministic order (smallest onset difference, then stable note ordering).
- **Onset+offset match:** the same onset rule, plus an absolute note-end
  difference of at most **max(100 ms, 20% of the reference duration)**.
- **TP / extra / missing:** TP is a one-to-one match; FP is an unmatched
  predicted note (extra); FN is an unmatched reference note (missing).
- **Octave errors:** after exact-pitch matching, otherwise-unmatched notes
  within the onset tolerance whose pitch differs by a nonzero multiple of 12
  are matched one-to-one as octave diagnostics. They never count as TP.
- **Precision / recall / F1:** `TP/(TP+FP)`, `TP/(TP+FN)`, and their harmonic
  mean. Undefined values are JSON `null` (`n/a` in Markdown); zero precision
  and recall with defined denominators gives F1 zero.
- **Micro:** sum TP/FP/FN/octave counts across fixtures, then calculate
  metrics from those totals. **Macro:** arithmetic mean of the defined
  per-fixture precision/recall/F1 values; undefined entries are excluded.
- **Families:** channel 9 is Drums; GM programs 32–39 are Bass, 24–31 Guitar,
  0–7 Keyboard, and everything else Other. A family without reference notes is
  not applicable to the family-loss gate.
- **Resources:** wall times are milliseconds but have deliberately different
  scopes. Basic Pitch `wall_ms` includes tempo estimation, all three Basic
  Pitch stem transcriptions, drum onset analysis, canonical score construction
  and exports. MR-MT3 `wall_ms` is only the adapter-reported MR-MT3 inference
  elapsed time; it excludes shared Demucs separation, tempo/vocal processing,
  canonical mapping and exports. The values are therefore **not equivalent
  end-to-end timings** and are not used by a default gate. Candidate peak RSS
  is the bounded inference subprocess's peak resident set in bytes. Baseline
  peak RSS is not collected and is reported as `n/a`.

## Actual synthetic results

### Per fixture

| Fixture | Model | Onset F1 | Onset+offset F1 | TP | Extra (FP) | Missing (FN) | Octave | Wall ms | Peak RSS bytes |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|
| pop_backbeat | basic_pitch | 0.496815 | 0.331210 | 39 | 55 | 24 | 3 | 23538 | n/a |
| pop_backbeat | mr_mt3 | 0.676056 | 0.197183 | 48 | 31 | 15 | 10 | 23039 | 974827520 |
| overlapping_ranges | basic_pitch | 0.500000 | 0.285714 | 42 | 57 | 27 | 3 | 18061 | n/a |
| overlapping_ranges | mr_mt3 | 0.635135 | 0.189189 | 47 | 32 | 22 | 11 | 22100 | 974561280 |

### Global micro

| Model | Metric | TP | Extra (FP) | Missing (FN) | Octave | Precision | Recall | F1 |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| basic_pitch | onset | 81 | 112 | 51 | 6 | 0.419689 | 0.613636 | 0.498462 |
| basic_pitch | onset+offset | 50 | 143 | 82 | 0 | 0.259067 | 0.378788 | 0.307692 |
| mr_mt3 | onset | 95 | 63 | 37 | 21 | 0.601266 | 0.719697 | 0.655172 |
| mr_mt3 | onset+offset | 28 | 130 | 104 | 0 | 0.177215 | 0.212121 | 0.193103 |

Global micro onset F1 increased by **15.671088 percentage points**. Global
micro onset+offset F1 changed by **-11.458886 points**.

### Global macro

| Model | Onset P / R / F1 | Onset+offset P / R / F1 |
|---|---|---|
| basic_pitch | 0.419568 / 0.613872 / 0.498408 | 0.259510 / 0.380262 / 0.308462 |
| mr_mt3 | 0.601266 / 0.721532 / 0.655596 | 0.177215 / 0.212560 / 0.193186 |

### Family micro

The two F1 columns after each model are onset and onset+offset. Counts are
onset TP/FP/FN; the JSON report also contains onset+offset counts and octave
diagnostics for every family.

| Family | basic_pitch TP/FP/FN | basic_pitch onset / onset+offset F1 | mr_mt3 TP/FP/FN | mr_mt3 onset / onset+offset F1 | Onset delta (points) |
|---|---:|---:|---:|---:|---:|
| Bass | 24/16/0 | 0.750000 / 0.656250 | 0/25/24 | 0.000000 / 0.000000 | -75.000000 |
| Drums | 14/30/34 | 0.304348 / 0.304348 | 48/28/0 | 0.774194 / 0.096774 | +46.984572 |
| Guitar | 0/0/30 | n/a / n/a | 24/3/6 | 0.842105 / 0.245614 | n/a (new defined coverage) |
| Keyboard | 16/93/8 | 0.240602 / 0.075188 | 14/16/10 | 0.518519 / 0.444444 | +27.791701 |
| Other | 0/0/6 | n/a / n/a | 0/0/6 | n/a / n/a | n/a (required comparison undefined) |

### Family macro F1

| Family | basic_pitch onset / onset+offset | mr_mt3 onset / onset+offset |
|---|---:|---:|
| Bass | 0.750733 / 0.657869 | 0.000000 / 0.000000 |
| Drums | 0.304348 / 0.304348 | 0.775000 / 0.096875 |
| Guitar | n/a / n/a | 0.840741 / 0.244444 |
| Keyboard | 0.241270 / 0.076190 | 0.516667 / 0.450000 |
| Other | n/a / n/a | n/a / n/a |

The candidate's 23 Bass octave diagnostics in the micro onset report explain
part of the Bass exact-pitch failure; octave errors are deliberately not
converted into true positives.

## Six default gates

| # | Required condition | Actual evidence | Status |
|---|---|---|---|
| 1 | Synthetic micro onset-F1 gain is at least 5 percentage points. | Gain +15.671088 points. | **CONFIRMED** |
| 2 | Every reference family loses at most 2 onset-F1 points; families without reference notes are N/A. | Bass -75.000000 points. Other has six reference notes but neither model produced a predicted note, so the required defined comparison failed. Drums, Guitar and Keyboard did not fail. | **FAILED** |
| 3 | Manual user-song A/B confirms the advantage and no systematic mapping errors. | No user songs were supplied; `manual_ab_confirmed=False`. | **UNCONFIRMED** |
| 4 | Inference-code and exact checkpoint licenses are checked and recorded. | `docs/model-licenses.md` records mt3-infer and vendored MR-MT3 code notices, the pinned checkpoint revision/hash, and the checkpoint model card's MIT declaration with its limitation. No new unsupported claim was added. | **CONFIRMED** |
| 5 | Linux CPU worker image builds reproducibly from lockfiles. | Final Task14 `docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .` exited 0; the image imported all adapters, verified the CPU PyTorch wheel, decoded/analysed audio, and passed the FluidSynth/FFmpeg/espeak smoke checks. | **CONFIRMED** |
| 6 | Real slow candidate and existing recovery/package regressions pass. | Real recovery 5/5; both Basic Pitch package cases 2/2; final full Russian-audio MR-MT3 candidate case 1/1, including preview, publication, manifest/hashes and source-audio exclusion. | **CONFIRMED** |

The raw runner records only its automatic metric result and conservatively
leaves every non-metric gate false. The confirmed license/build/regression
statuses above come from the subsequent evidence in this document; the raw
report was not rewritten.

Gates 2 and 3 independently require the default to remain `basic_pitch` even
if every later environment/regression gate passes.

## Regression evidence

All commands ran against final production HEAD
`10467bdbaba673be9b0e430d806a0e535094a237`, without changing defaults.

| Check | Command / scope | Result |
|---|---|---|
| Go unit | `go test ./...` | PASS |
| Go integration | `go test ./... -tags=integration -count=1` | PASS |
| Worker fast | `uv run --locked --directory worker pytest -m 'not slow' --strict-markers` | 897 passed, 1 skipped, 19 deselected |
| Frontend | Node 22.23.5, `npm test && npm run build` in `web/` | PASS (24 files, 349 tests; build exit 0). First run had one 5 s timeout during the concurrent Docker build; unchanged rerun passed, final verification took 11.13 s. |
| Compose | `docker compose -f deploy/docker-compose.yml config --quiet` | PASS |
| Linux worker build | `docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .` | PASS (exit 0; locked CPU image and runtime smoke checks) |
| Real recovery | `worker/tests/test_recovery_real.py -m slow` on an isolated Compose stack | PASS (5/5, 50.19 s) |
| Real baseline packages | Both `worker/tests/test_real_pipeline.py -m slow` cases with Basic Pitch | PASS (2/2, 220.06 s) |
| Real candidate package | Full `ru-audio.wav` case with `KARAOKE_ACCEPT_SCORE_TRANSCRIBER=mr_mt3` | PASS (1/1, 136.88 s; pinned checkpoint/raw MIDI/package assertions) |
| Baseline browser | Task13 Chromium/Firefox/WebKit acceptance, 7 passed | Not rerun: Task14 changes no frontend behavior; default remains Basic Pitch |

Local command logs are under ignored `.data/score-evaluation/` with the
`task14-` prefix. Isolated Compose projects are stopped without `-v`; the
original Karaoke, ProdFlow and unrelated services are not touched.

## stem_ensemble (2026-12)

Synthetic run of the `stem_ensemble` transcriber against the `basic_pitch`
baseline on both fixtures (`pop_backbeat`, `overlapping_ranges`). No user
songs (`user_song_count=0`), no external API, no deployment default change:
`basic_pitch` stays the default and `stem_ensemble` stays an explicit choice.
The runner calls the same `pipeline.ensemble_score` code path as the
`transcribe_score` stage (Beat This! grid, per-stem Basic Pitch presets,
quantization, in-house drum classifier, `ensemble` layout); the baseline
shares one `htdemucs` separation, the ensemble gets its own `htdemucs_6s`
separation.

### Setup

- Code: commit `565402f` (`feat(eval): stem_ensemble in the score evaluation
  runner`), mounted read-only over the locked worker image built from
  `eed4387` (`PYTHONPATH=/src/worker`; site-packages untouched).
- SoundFont: the verified FluidR3_GM, SHA-256
  `74594e8f4250680adf590507a306655a299935343583256f3b722c48a1bc1cb0`.
- Models: Demucs `htdemucs` and `htdemucs_6s` in the Hugging Face cache of
  the model-cache volume; Beat This! `final0` checkpoint, SHA-256
  `8c328b45f59d8dd3dff219253ff6a8d6482be57d0133a29140e2febbf8eb8331`, mounted
  read-only; Basic Pitch model from its wheel. The run itself was offline
  (`--network none`, `HF_HUB_OFFLINE=1`); `htdemucs` had been prefetched once
  beforehand from its official Hugging Face repository.
- Settings: worker defaults (`DEMUCS_MODEL=htdemucs` for the baseline,
  `htdemucs_6s` for the ensemble, `other_program=0`, presets/grid/classifier
  versions as pinned in the code).

Command (Git Bash on Windows; `<repo>` is the checkout, `<out>` an empty
local directory that becomes `.data/score-evaluation` inside the container,
`<ckpt>` the verified Beat This! checkpoint, `<sf2>` the SoundFont):

```sh
MSYS_NO_PATHCONV=1 docker run --rm --network none \
  -v '<repo>/scripts:/src/scripts:ro' -v '<repo>/worker:/src/worker:ro' \
  -v '<out>:/src/.data/score-evaluation' \
  -v '<sf2>:/sf/FluidR3_GM.sf2:ro' \
  -v <model-cache-volume>:/models \
  -v '<ckpt>:/models/beat-this/8c328b45f59d8dd3dff219253ff6a8d6482be57d0133a29140e2febbf8eb8331/final0.ckpt:ro' \
  -e PYTHONPATH=/src/worker -e HF_HUB_OFFLINE=1 -e PYTHONDONTWRITEBYTECODE=1 \
  <worker-image> sh -c 'cd /src && python scripts/evaluate_score_models.py --soundfont /sf/FluidR3_GM.sf2 --out /src/.data/score-evaluation/t18 --models basic_pitch stem_ensemble'
```

The whole container run (rendering, both separations and both models for
both fixtures) took 184 s on the CPU host.

### Per fixture

`Wall ms` is the transcription only: separation is excluded for both models
(the ensemble's includes Beat This!, five Basic Pitch stems, the drum
classifier, quantization, score build and exports).

| Fixture | Model | Onset F1 | Onset+offset F1 | TP | FP | FN | Octave | Wall ms |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| pop_backbeat | basic_pitch | 0.516556 | 0.344371 | 39 | 49 | 24 | 3 | 28064 |
| pop_backbeat | stem_ensemble | 0.748299 | 0.517007 | 55 | 29 | 8 | 2 | 30229 |
| overlapping_ranges | basic_pitch | 0.473373 | 0.307692 | 40 | 60 | 29 | 4 | 18235 |
| overlapping_ranges | stem_ensemble | 0.577320 | 0.412371 | 56 | 69 | 13 | 4 | 32738 |

The ensemble's Beat This! tempo map was one tempo of 120.0 BPM on both
fixtures (the reference tempo); 24 raw drum onsets per fixture; 55 and 90
pitched notes snapped to the grid.

### Global micro (both fixtures)

| Model | Metric | TP | FP | FN | Octave | Precision | Recall | F1 |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| basic_pitch | onset | 79 | 109 | 53 | 7 | 0.420213 | 0.598485 | 0.493750 |
| basic_pitch | onset+offset | 52 | 136 | 80 | 0 | 0.276596 | 0.393939 | 0.325000 |
| stem_ensemble | onset | 111 | 98 | 21 | 6 | 0.531100 | 0.840909 | 0.651026 |
| stem_ensemble | onset+offset | 78 | 131 | 54 | 0 | 0.373206 | 0.590909 | 0.457478 |

Macro onset F1: basic_pitch 0.494965, stem_ensemble 0.662809.

### Families (micro, onset counts)

| Family | basic_pitch TP/FP/FN | basic_pitch onset / onset+offset F1 | stem_ensemble TP/FP/FN | stem_ensemble onset / onset+offset F1 |
|---|---:|---:|---:|---:|
| Bass | 24/14/0 | 0.774194 / 0.677419 | 20/1/4 | 0.888889 / 0.711111 |
| Drums | 14/30/34 | 0.304348 / 0.304348 | 48/0/0 | 1.000000 / 1.000000 |
| Guitar | 0/0/30 | n/a / n/a | 1/18/29 | 0.040816 / 0.000000 |
| Keyboard | 15/91/9 | 0.230769 / 0.076923 | 14/90/10 | 0.218750 / 0.062500 |
| Other | 0/0/6 | n/a / n/a | 0/17/6 | 0.000000 / 0.000000 |

### Drum classes (micro onset, both fixtures)

Per GM pitch of the channel-9 tracks (`evaluation.drum_classes`; the
references use exactly 36, 38 and 42, 16 hits each).

| GM pitch | basic_pitch TP/FP/FN | basic_pitch F1 | stem_ensemble TP/FP/FN | stem_ensemble F1 |
|---|---:|---:|---:|---:|
| 36 kick | 14/30/2 | 0.466667 | 16/0/0 | 1.000000 |
| 38 snare | 0/0/16 | n/a | 16/0/0 | 1.000000 |
| 42 closed hi-hat | 0/0/16 | n/a | 16/0/0 | 1.000000 |

### Gate: stem_ensemble vs basic_pitch

The runner's `ensemble_gate` (the automatic metric part of the default gate,
reported only; the default is not changed):

- micro onset F1 gain **+15.727639 points** (passes the 5-point rule);
- family onset F1 deltas: Bass +11.469534, Drums +69.565217, Keyboard
  -1.201923 (within the 2-point allowance), Guitar n/a (new defined
  coverage, not a failure), Other n/a;
- `metrics_pass=false`, reason `other_onset_f1_loss_above_2_points`: Other
  has six reference notes, the baseline predicted none (undefined F1) and
  the ensemble predicted 17 wrong ones (F1 0), which the gate treats as a
  failed defined comparison.

The family comparison is not like-for-like: the classic baseline plays the
Demucs "other" stem on program 0, so its Keyboard row is the other stem,
while the ensemble's Keyboard row is the `htdemucs_6s` piano stem; the
baseline never has an Other track at all. The Other failure follows from
that layout difference, not from a regression of a stem both models share.

### Spec targets

| Target | Result | Status |
|---|---|---|
| Drums onset F1 above 0.30 | 1.000000 | **met** |
| Keyboard false positives below true positives | FP 90, TP 14 | **not met** |
| Bass onset F1 at least 0.75 | 0.888889 | **met** |

The synthetic drums are clean SoundFont hits, so the perfect drum score is
an upper bound, not a real-song expectation. The keyboard family remains
dominated by false positives (the `htdemucs_6s` piano stem and Basic Pitch
leakage), the guitar stem yields almost nothing on the synthetic acoustic
guitar, and the Other stem produces wrong notes for the strings. The
baseline numbers differ slightly from the Task 14 run above (for example
Bass 0.774194 vs 0.750000) because this run used a newer image and
dependency set; both models in this section ran in the same container.
