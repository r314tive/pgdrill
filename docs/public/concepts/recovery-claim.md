# Recovery claim

Recovery claim - это точное утверждение, которое должна подтвердить конкретная
попытка восстановления.

## Каноническая формулировка

> Backup `<provider-scoped-id>` для cluster `<cluster>` был восстановлен в
> isolated target `<target>` до `<recovery-point>`. Восстановленный PostgreSQL
> `<version>` прошел `<required probes>`, policy limits `<limits>` выполнены,
> owned cleanup доказан. Результат относится к attempt `<attempt-id>` и времени
> `<timestamp>`.

## Обязательные части

| Часть | Пример |
| --- | --- |
| Источник | `barman:main/20260818T010001` |
| Selection | explicit backup ID или `latest_available` |
| Recovery point | latest, timestamp, LSN или XID |
| Target | isolated local worker или owned CNPG verify cluster |
| Checks | readiness, SQL assertion, amcheck, schema dump |
| Limits | RTO 2h, RPO 15m, backup age 24h |
| Cleanup | выполненный configured cleanup contract; при delete policy - отсутствие owned target |
| Identity | pgdrill version, commit, run ID, attempt ID, config digest |

## Recovery claim не равен backup claim

Backup catalog, checksum или provider `check` могут быть частью evidence, но не
заменяют physical restore и PostgreSQL startup. Точно так же успешный startup
без data probes не доказывает correctness требуемых данных.

## Recovery point

Для `latest` отчет должен показать, до какой реально наблюдаемой точки дошел
replay. Для timestamp/LSN/XID требуется evidence достижения requested target,
а не только наличие recovery setting.

Если WAL закончились до согласованной точки, результат должен быть failure с
явной причиной. «Больше WAL сейчас нет» может быть operational stop condition,
но не автоматически успешный recovery target.

## RTO и RPO

- RTO измеряется на определенном lifecycle boundary и конкретном target.
- RPO требует сравнимой source/reference точки и recovered point.
- backup age не является RPO.
- demo volume не создает production performance claim.

## Допустимая формулировка результата

Хорошо:

> На 18 августа backup X восстановлен до timestamp Y на worker Z; probes A/B/C
> и cleanup прошли, measured RTO составил N.

Нельзя:

> Все backup клиента гарантированно восстановимы, а production RTO равен N.

Для расширения claim нужна серия representative drills и отдельная evidence
для каждой version/topology/storage cell.
