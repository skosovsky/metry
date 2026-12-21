# Работа с metry

Начни с [AGENTS.md](../AGENTS.md) и [примера с экспортом в память](../examples/enrich/main.go).

## Карта

- [Архитектура](architecture.md) и [решение о границах модулей](decisions/0001-modules.md).
- [Установка и API](../README.md), [владение SDK](../INTEGRATION.md), [конфиденциальность](../PRIVACY.md), [gRPC](../middleware/grpc/README.md).
- [Контракт GenAI](../genai/CONTRACT.md), [семантика](../genai/SEMANTICS.md), [исходы](../genai/OUTCOMES.md), [адаптеры](../genai/INTEGRATION_MAPPING.md), [миграция](../genai/MIGRATION.md).
- [Проверки](verification.md), [замеры ядра](../BENCHMARKS.md) и [GenAI](../genai/BENCHMARKS.md).
- [Выпуск и восстановление](release/runbook.md), [переход на v0.11.0](releases/v0.11.0/NOTICE.md), [потребители](releases/v0.11.0/consumers.md).

## Задачи

Одна задача — один файл в tasks/, следующий свободный номер и короткое имя латиницей, например `0041-otlp-fixture.md`. Сохраняй четыре цифры при обработке YAML. Укажи дату создания и приоритет high, medium или low.

```markdown
---
id: 0041
title: Проверить экспорт OTLP
status: todo
priority: medium
created: 2026-12-21
---

## Зачем
Какую проблему видит потребитель.

## Что сделать
Границы изменения и ссылка на контракт.

## Критерии готовности
Наблюдаемый результат и воспроизводимая команда.

## Заметки
Решения, ограничения и ссылка на коммит.
```

Перед работой смени todo на in-progress. При блокировке поставь blocked и запиши, что требуется для продолжения. После проверки добавь ссылку на коммит реализации и поставь done. Значимые решения записывай в decisions/ с контекстом, решением и последствиями.

## Перенесённые задачи

Карточки ниже закрыты по историческим журналам. Приоритет medium назначен при переносе, даты взяты из исходных заданий. Старые чекбоксы сохранены как часть требований. Оригинал № 23 и журнал в .cursor/tasks/ остаются архивными копиями. [План релиза](history/v0.11.0/README.md) и [карта покрытия](history/v0.11.0/COVERAGE.md) предшествуют [приёмке](history/v0.11.0/acceptance.txt). Их команды, пути к внешним исследованиям и версии не относятся к текущей установке.

- [0023 · исправить дефекты telemetry и привести публичные контракты в порядок](tasks/0023-telemetry-contracts.md)
- [0024 · Устранить лишние allocations в scope lookup и domain metrics](tasks/0024-performance-memory.md)
- [0025 · Подготовить metry к полному clear break и команде make release](tasks/0025-release-contract.md)
- [0026 · Закрепить Go и устранить известные находки x/net](tasks/0026-toolchain.md)
- [0027 · Защитить локальные поля slog при раскрытии групп](tasks/0027-log-ownership.md)
- [0028 · Возвращать ошибку создания ExecutorWrap и проверить остановку после работы](tasks/0028-executor-lifecycle.md)
- [0029 · Исключить запись GenAI в чужой спан по одному context.Context](tasks/0029-span-ownership.md)
- [0030 · Миграция OTel 1 — согласовать ресурс с SDK 1.48](tasks/0030-sdk-resource.md)
- [0031 · Миграция OTel 2 — исключить query из телеметрии otelhttp 0.73](tasks/0031-http-query.md)
- [0032 · Обновить вложенные транспорты и сверить все графы модулей](tasks/0032-transport-graph.md)
- [0033 · Сменить профиль GenAI и запросы панелей одной версией](tasks/0033-genai-profile.md)
- [0034 · Ограничивать захват содержимого на участке запроса](tasks/0034-capture-policy.md)
- [0035 · Разделить качество проверок, их охват и доставку оценок](tasks/0035-evaluation-coverage.md)
- [0036 · Свести дельты и накопительные снимки без хранения потока](tasks/0036-stream-usage.md)
- [0037 · Показать стоимость и задержку физических попыток](tasks/0037-cost-attempts.md)
- [0038 · Проверить воспроизводимость кейса, ранжирование и версии инструкций](tasks/0038-observation-pilots.md)
- [0039 · Проверить внешний модуль и композицию через общий SDK](tasks/0039-consumers.md)
- [0040 · Проверить полный переход v0.10.2 → v0.11.0 и подготовить NOTICE](tasks/0040-notice-and-acceptance.md)
