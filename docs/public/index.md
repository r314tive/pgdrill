# pgdrill

Из какой копии мы восстановились? На какой транзакции остановился PostgreSQL?
Сколько времени заняло восстановление и какие данные увидело приложение?

В демо после резервного копирования фиксируются две транзакции. Первая
добавляет строку 101, вторая — 102. Выбираем момент между ними. Сервер
принимает подключения и при слишком ранней остановке. Поэтому проверяем
данные через SQL. Строка 101 должна быть видна, а 102 — отсутствовать.

Проект до версии 1.0. [Соберите CLI](installation.md) и начните с `make demo`
в изолированной среде.

## Выберите свой маршрут

<div class="grid cards" markdown>

-   :material-database-check-outline: **Я впервые запускаю pgdrill**

    ---

    Подготовьте изолированный restore target, выполните preflight, выберите
    backup, запустите физическое восстановление и проверьте отчет.

    [:octicons-arrow-right-24: Начать первый drill](first-drill.md)

-   :material-transit-connection-variant: **Я проверяю совместимость**

    ---

    Сопоставьте версии PostgreSQL, backup provider, платформу и recovery target
    с точными наблюдениями, на которых основаны текущие claims.

    [:octicons-arrow-right-24: Открыть матрицу](reference/compatibility.md)

-   :material-shield-check-outline: **Я отвечаю за эксплуатацию**

    ---

    Определите права, capacity, расписание, retention evidence, monitoring и
    процедуру восстановления прерванных попыток.

    [:octicons-arrow-right-24: Открыть operator guide](operations/deployment.md)

</div>

## Что делает pgdrill

```text
backup catalog -> deterministic selection -> disposable restore
               -> PostgreSQL start -> recovery proof + probes
               -> configured cleanup -> policy -> validated evidence
```

pgdrill оркестрирует существующие инструменты:

- WAL-G;
- Barman;
- pgBackRest;
- pg_probackup;
- `pg_verifybackup`, `pg_isready`, `pg_amcheck`, `pg_dump` и SQL probes;
- CloudNativePG restore verification через отдельный guarded lifecycle.

Он не создает собственный backup format, не заменяет retention и не принимает
наличие файла или успешный exit code backup tool за доказательство
восстановимости.

## Самый короткий безопасный путь

1. Проверьте checksum и `pgdrill version`.
2. Подготовьте отдельного пользователя и disposable target.
3. Создайте и проверьте [конфигурацию для своего провайдера](configuration.md).
4. Выполните `pgdrill doctor`.
5. Выполните `pgdrill catalog list`.
6. До `pgdrill run` письменно зафиксируйте recovery claim и cleanup boundary.
7. После run проверяйте не только exit code, но и terminal report.

## Где выполняется восстановление

Engine работает внутри выбранного инфраструктурного контура. Backup data и
восстановленный PostgreSQL не должны передаваться во внешний control plane.
Текущая версия CLI-first и не требует SaaS или web UI.

## Основные документы

| Задача | Документ |
| --- | --- |
| Понять границы продукта | [Обзор](overview.md) |
| Установить и проверить бинарник | [Установка](installation.md) |
| Провести первый drill | [Первый drill](first-drill.md) |
| Настроить provider, target и policy | [Конфигурация](configuration.md) |
| Сформулировать корректный recovery claim | [Recovery claim](concepts/recovery-claim.md) |
| Разобрать отчет и evidence | [Отчеты и evidence](evidence.md) |
| Найти причину остановки | [Troubleshooting](operations/troubleshooting.md) |
| Проверить версионную границу | [Совместимость](reference/compatibility.md) |
