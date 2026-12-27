# Обзор продукта

## Проблема

Успешный backup job доказывает только то, что конкретная операция создания
backup завершилась по правилам provider. Он не доказывает одновременно, что:

- выбранный backup читается сейчас;
- нужные WAL доступны до требуемой точки;
- restore-команды совместимы с текущими версиями;
- PostgreSQL стартует после восстановления;
- данные проходят согласованные проверки;
- восстановление укладывается в RTO/RPO;
- временный target удаляется без воздействия на чужие ресурсы.

pgdrill превращает эти вопросы в один ограниченный и повторяемый recovery
drill с машинно-читаемым результатом.

## Модель

| Компонент | Ответственность |
| --- | --- |
| Provider adapter | Читает catalog, валидирует выбранный backup и строит provider-specific restore plan. |
| Restore target | Владеет disposable storage и runtime восстановленного PostgreSQL. |
| Recovery target | Определяет `latest`, timestamp, LSN, XID или другую поддержанную точку остановки. |
| Probe | Проверяет доступность, SQL assertion, amcheck или dump восстановленной базы. |
| Recovery policy | Сопоставляет evidence с RTO, RPO, backup age, recovery target и cleanup requirements. |
| Evidence sink | Записывает terminal report, command evidence, checkpoints и optional history. |

Provider остается на границе системы. Core не интерпретирует внутренний backup
format и не реализует перенос данных вместо WAL-G, Barman, pgBackRest или
pg_probackup.

## Режимы исполнения

### Полный local drill

`pgdrill run` поддерживает `target.type: local`. Он выбирает backup,
восстанавливает его в принадлежащий попытке каталог, запускает PostgreSQL,
доказывает recovery target, выполняет probes и configured cleanup, затем
оценивает policy.

### CloudNativePG verification

Kubernetes выполняется отдельной командой `pgdrill target verify`. Ресурсы
создаются только после явного `-confirm-create`, имеют ownership labels и
удаляются через guarded lifecycle. Это не тот же execution path, что local
`run`.

## Что означает passed

`passed` относится только к фактам конкретной попытки:

- конкретному backup ID;
- конкретной recovery point;
- конкретным provider/PostgreSQL/pgdrill версиям;
- конкретному restore target и capacity;
- конкретному набору probes и policy;
- конкретному времени выполнения.

Он не означает, что любой backup восстановим, production RTO гарантирован или
приложение полностью корректно. См. [Recovery claim](concepts/recovery-claim.md).

## Что не входит в продукт

- создание backup и WAL archive;
- provider retention;
- исправление поврежденного backup;
- автоматическое изменение production PostgreSQL;
- generic remote shell orchestration;
- хранение customer credentials;
- постоянный scheduler или hosted control plane в текущем engine release;
- гарантия данных, которые не проверяет явный probe.
