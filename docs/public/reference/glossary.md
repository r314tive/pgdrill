# Глоссарий

**Artifact**
Большой evidence object, сохраненный content-addressed по digest.

**Attempt**
Одно физическое исполнение логического run. Имеет уникальный attempt ID.

**Backup catalog**
Нормализованный список backup metadata, прочитанный provider adapter.

**Cleanup proof**
Evidence, что configured cleanup contract выполнен. При delete policy это
включает доказательство отсутствия owned target; retention policy может
сохранять остановленный target.

**Drill**
Фактическое восстановление backup в disposable target с проверками и отчетом.

**Evidence**
Структурированные факты: identities, commands, timings, observations, probes,
policy verdicts и cleanup state.

**Field observation**
Сохраненный реальный drill для exact version/topology cell.

**LSN**
PostgreSQL Log Sequence Number, позиция в WAL stream.

**PITR**
Point-in-time recovery до заданного timestamp/LSN/XID.

**Probe**
Проверка restored PostgreSQL: readiness, SQL assertion, amcheck или dump.

**Provider**
Существующая backup system, например WAL-G, Barman, pgBackRest или
pg_probackup.

**Recovery claim**
Точное утверждение, которое должна доказать attempt.

**Recovery policy**
Набор требований к RTO, RPO, backup age, recovery target и cleanup.

**Recovery target**
Точка, до которой должен дойти recovery: latest, timestamp, LSN или XID.

**Restore target**
Изолированная среда, где создается recovered PostgreSQL.

**RPO**
Допустимая потеря данных относительно согласованной reference point.

**RTO**
Допустимое время достижения согласованной usable recovery boundary.

**Run**
Логическая проверка, которая может иметь несколько attempts/retries.

**Terminal report**
Финальный validated JSON result попытки. Missing report не является success.

**Unknown**
Статус, при котором обязательного evidence недостаточно для pass или fail.

**WAL**
PostgreSQL Write-Ahead Log, необходимый для crash recovery и PITR.
