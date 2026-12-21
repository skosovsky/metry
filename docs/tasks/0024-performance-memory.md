---
id: 0024
title: "Устранить лишние allocations в scope lookup и domain metrics"
status: done
priority: medium
created: 2026-10-12
---

## Зачем

Сократить выделения памяти при чтении scope и преобразовании меток.

## Что сделать

Устранить лишние allocations в scope lookup и domain metrics. Подробное задание сохранено ниже.

## Критерии готовности

Выполнены измеримые пороги из исходного задания и сохранены инварианты API.

## Заметки

Принято в [3353be1](https://github.com/skosovsky/metry/commit/3353be1). [Результаты](../../.cursor/tasks/evidence/performance-memory-2026-10-12/implementation/report.md), доработка db181a8.

### Исходное задание

> Архив. Указанные здесь версии, команды и состояние чекбоксов относятся к моменту постановки.

## Цель задачи
Уменьшить CPU и временную память на горячих путях metry без изменения публичного API, ownership, privacy/provenance и telemetry semantics. Подтвержденный приоритет: чтение scope из контекста и преобразование domain metric labels. Это задача реализации, аудит не внедряет исправление.

## База и воспроизведение
База: `215af3ee33bcc4b58f0b532da1b1958c3990bb8a`. Исследование на `git archive HEAD` в `/tmp/library-audit-metry-20261012`; оригинальный checkout не изменён. Evidence: `ai-libs/reviews/library-performance-2026-10-12/metry/`, включая исходники AAA repro и raw logs. Воспроизведение: архивировать commit, положить `repro/audit_performance_test.go` в корень и `repro/genai/audit_performance_test.go` в `genai/`; выполнить команды из report.md с GOWORK=off. TestAuditScopeLookupCopies фиксирует патологию baseline, после исправления заменить assertion на целевой бюджет (его падение после оптимизации ожидаемо).

## Подтверждённые причины
1. `genai/scope_context.go:38`: ScopeFromContext вызывает enrichment.String четыре раза, даже когда все поля уже заданы private scope. `internal/enrichment/context.go:46` каждый раз вызывает Values, выделяя detached snapshot всей ledger. Это read-only чтение, но расход временной памяти линейно зависит от нерелевантных атрибутов.
2. `metrics_registry.go:64,83,102`: Histogram/Counter/Gauge копируют Labels в промежуточную map, затем конвертируют в собственный []attribute.KeyValue. Прямое преобразование уже создаёт detached результат; метрики с большим набором labels получают лишние выделения. Контрольный benchmark конвертации не является реализацией исправления.

## Измеренный baseline (Darwin arm64, Apple M1 Max, 3 samples)

| Путь | B/op | allocs/op | median ns/op |
|---|---:|---:|---:|
| Complete Scope +0 ledger values | 0 | 0 | 39.95 |
| Complete Scope +8 values | 1792 | 4 | 539.3 |
| Complete Scope +64 values | 16384 | 4 | 3702 |
| Complete Scope +256 values | 65536 | 4 | 13048 |
| Labels64 copy+convert | 9768 | 4 | 3197 |
| Labels64 direct convert (контроль) | 4864 | 1 | 1366 |
| Labels256 copy+convert | 36904 | 4 | 12983 |
| Labels256 direct convert (контроль) | 18432 | 1 | 5388 |
| Counter→noop 64 labels | ~24400 | 9 | 15253 |
| Counter→noop 256 labels | 92240 | 9 | 73459 |
| Zero-value counter (0/8/64/256 labels) | 0 | 0 | ~2.2 |

Это временные выделения, не измерение retained heap и не доказательство утечки. 64/256 labels — scaling stress, не рекомендация использовать столько dimensions. Для 8 labels map остается на stack: allocations одинаковы (1), но copy+convert median 306.6 ns против 186.9 ns у direct convert.

## Scope реализации
- Spec/contract-first зафиксировать внутренний read-only accessor для enrichment и бюджет scope lookup; сохранить Values как detached snapshot.
- Устранить копирование ledger для String и лишние fallback lookups при полном private scope; можно объединить поиск недостающих четырёх значений в один проход.
- Устранить промежуточную Labels map на трёх recording-путях, сохраняя фильтрацию пустых ключей/значений и detached OTel attributes.
- Добавить постоянные benchmark и meaningful AAA tests; fixture generation вне измеряемого участка. Проверить context/log hot paths на аналогичные копии; расширять изменения только при собственном benchmark и регрессиях семантики.
- Не вводить глобальный/неограниченный cache ради уменьшения allocs. Не менять бизнес-данные, payload policies, sampling, exporters, зависимости и consumers.

## Инварианты
- Local/private precedence, явно допущенная remote provenance и игнорирование произвольного OTel baggage сохраняются. При частичном scope fallback применяется только к незаполненным полям; typed non-string не превращается в string.
- Values остаётся защитной копией; Put не меняет предков; конкурентные read-only операции безопасны. Оптимизация не отдаёт mutable внутренний slice наружу.
- Последующая мутация labels вызывающим кодом не меняет уже переданные attributes. Конкурентная мутация caller map во время записи не объявляется поддерживаемой без отдельного контракта.
- Zero-value metric/disabled path остаётся 0 alloc/op; значения, timestamps, units и cardinality overflow неизменны.
- Cardinality cache bounded в пределах series budget: подтверждено 10k комбинациями, budget32, 29 retained + reserved overflow; это не дефект и границу нельзя ослаблять.

## Измеримые gates
- ScopeFromContext для complete private scope и unrelated ledger размеров 0/8/64/256: 0 B/op, 0 allocs/op; стоимость не зависит линейно от ledger size.
- String trusted lookup и partial-scope fallback: 0 heap allocations/read при сохранении результата; CPU может зависеть от длины поиска.
- Преобразование labels: не больше 1 alloc/op для непустых 8/64/256 labels; empty 0. Full Add/Record сравнить с зафиксированным baseline на noop и локальном in-memory reader; не регрессировать B/op и allocs/op ни на одном размере, подтвердить сокращение для 64/256.
- Не регрессировать median ns/op более 10% на одинаковом окружении с минимум 5 samples; нестабильность измерений требует повторного paired сравнения, а не объявления PASS.
- Root `go test ./...`, `go test -race ./...`; отдельно relevant nested modules `middleware/grpc` и `integration/otlp` через локальные tests без внешних endpoint. Privacy, propagation, scope, metrics, shutdown contracts обязательны. Сохранить baseline/candidate commit, Go/OS/arch, команды и raw logs.

## Приёмка двумя независимыми субагентами
Оба проверяют один и тот же final candidate commit и evidence, без участия в реализации.
1. Reviewer полноты: таблица каждого пункта scope/gates/invariants → source/test/evidence; полнота 100%, измерения и недостающие проверки нельзя помечать выполненными по плану.
2. Reviewer корректности: независимое ревью ownership, concurrency, provenance/privacy, disabled behavior, cardinality и тестов; нет найденных неисправленных ошибок. Это результат проверки, не доказательство отсутствия всех возможных ошибок.
После правок повторить затронутые проверки и получить обе финальные оценки на том же candidate.


## Локальный пакет доказательств и правила завершения

Самодостаточный пакет исходного аудита расположен рядом с задачей: `.cursor/tasks/evidence/performance-memory-2026-10-12/` от корня этой библиотеки. Он содержит probes, raw logs и описание исследования; упоминания `ai-libs` и `/tmp` выше обозначают исходное место аудита, а не обязательные зависимости будущих проверок. Репозиторий библиотеки является единственным scope реализации.

Для воспроизведения создать изолированный checkout указанного baseline SHA, перенести probe-файлы в пакеты, указанные в report/README, и выполнить сохранённые команды с `GOWORK=off` и writable `GOCACHE`. Сохранённый `audit-run.py` сериализует Go-процессы, если воспроизводятся несколько аудитов: вызвать `python3 <путь-к-evidence>/audit-run.py go test ...` из нужного пакета/модуля. Установки cache/lock сами по себе не влияют на контракты библиотеки. Benchmark запускать отдельно от компиляции/race/другой тяжёлой нагрузки. Если baseline требует свою Go toolchain, сохранить её для candidate comparison.

Исходные characterization tests намеренно фиксируют старую неэффективность/retention. Их PASS подтверждает finding, а не завершение задачи; после исправления создать regression assertions на целевой контракт, не сохранять ожидание старого дефекта. Перенести постоянные regression tests/benchmarks в обычные test packages библиотеки. Не переносить затраты measured invocation в fixture setup ради gate.

Для окончательной приёмки заранее зафиксировать атомарный список обязательных требований. Reviewer A считает `100 × PASS / total`; FAIL, NOT RUN и частичные результаты не засчитываются. Reviewer B независимо ищет correctness/concurrency/compatibility ошибки и контрпримеры. DONE требует 100%/APPROVE A, APPROVE B без найденных неисправленных ошибок, все обязательные gates/checks PASS на одном final commit/tree. Новые изменения после verdict требуют повторной проверки затронутых требований обоими. Не менять знаменатель/пороги задним числом ради приёмки. Указать ограничения проверки: отсутствие найденных ошибок не является абсолютной гарантией.

Эта постановка не разрешает публикацию релиза, обновление consumer pins, изменения соседних библиотек или ослабление защит ради производительности. Текущий результат — исследование и задача; production-исправление ещё не выполнено.

## Goal

```text
Выполни .cursor/tasks/performance-memory-2026-10-12.md. Доведи до приёмки двумя независимыми субагентами: полнота 100%, отсутствие найденных неисправленных ошибок.
```
