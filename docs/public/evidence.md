# Отчеты и evidence

## Terminal report

JSON report является primary result. Логи полезны для диагностики, но не должны
использоваться вместо validated report.

```sh
pgdrill report show /var/lib/pgdrill/reports/cluster-a/current.json
```

Текстовая сводка отделяет записанный статус от границ результата. `Not set`
перечисляет политики со статусом `not_configured`; `none recorded` не
доказывает, что исторический отчёт охватывал все политики. Отсутствующие данные
политики обозначаются как `not recorded`. `Cleanup` показывает записанный
вердикт политики очистки и его основание, а не новую проверку файловой системы.
Успешная очистка по согласованным настройкам может сохранять данные: она не
означает удаление каждого восстановленного файла.

Для старых поддерживаемых схем выводится отметка `Historical schema`.
Чтение такого отчёта не приводит его доказательства к требованиям текущего
engine. `report show` возвращает `0`, если прочитал и показал корректный отчёт,
даже когда сам drill завершился неуспешно. Для автоматизации проверяйте `status`
отчёта, а не код завершения команды просмотра. При чтении действуют правила
валидации схемы, в том числе проверка согласованности политики там, где она
обязательна. Текстовый вывод показывает сохранённые вердикты, не запуская drill заново.

Проверьте:

- schema version;
- pgdrill version/commit;
- run и attempt IDs;
- config/spec digest;
- provider identity и selected backup;
- recovery target и observed recovery point;
- command evidence и truncation flags;
- probe reports;
- policy verdicts;
- operation checkpoints;
- cleanup evidence;
- terminal status/failure stage.

## Metrics

Prometheus text экспортируется только из уже сохраненного report:

```sh
pgdrill report metrics /var/lib/pgdrill/reports/cluster-a/current.json
```

Алертинг должен учитывать:

- non-zero process exit;
- missing terminal report;
- failed/aborted status;
- required unknown policy;
- stale last successful drill;
- unresolved cleanup/recovery attempt.

## History

History включается явно:

```sh
pgdrill run \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-dir /var/lib/pgdrill/history

pgdrill history list -store /var/lib/pgdrill/history
pgdrill history show -store /var/lib/pgdrill/history -attempt-id cluster-a-20260818-a1 cluster-a-20260818
pgdrill history verify -store /var/lib/pgdrill/history
```

Run ID объединяет одну логическую проверку, attempt ID уникален для каждого
исполнения. Scheduler retry обязан создать новый attempt ID.

Если у попытки есть итоговый отчёт, `history show` показывает её сборку,
провайдера, выбранную резервную копию, целевое окружение, запрошенную точку
восстановления и время подтверждения восстановления. Таблица политик содержит
те же признаки обязательности, лимиты, наблюдения, основания и сообщения, что
и `report show`. Это данные конкретной попытки: незавершённая попытка не
наследует их от предыдущего успешного запуска.
Сводка цели восстановления включает `timeline` и `inclusive`, если они явно
записаны. Для отсутствующих параметров не подставляются предполагаемые
значения по умолчанию; запрошенная точка не является новым наблюдением
состояния сервера.

`unknown` означает, что записанных доказательств недостаточно для настроенной
политики. Это не нулевое измерение и не обязательный признак повреждения
резервной копии. Обязательный вердикт `unknown` не позволяет получить `passed`.
Прежде чем менять лимит или повторять восстановление, проверьте
[основание вердикта](operations/troubleshooting.md#policy-is-failed-or-unknown).

## Artifacts

Большое evidence может храниться content-addressed отдельно, а report содержит
digest reference.

```sh
pgdrill artifact verify \
  -store /var/lib/pgdrill/reports/cluster-a/current.json.artifacts \
  -history-store /var/lib/pgdrill/history
```

Verification должна использовать полный history scope, иначе garbage
collection может не увидеть live reference.

## Retention

`history prune` и `artifact gc` сначала строят dry-run plan. Mutation требует
точного `sha256:` digest через `-confirm`. Не применяйте plan после изменения
store: постройте и проверьте новый.

## Sensitivity

Redaction уменьшает риск, но report остается potentially sensitive. Не
публикуйте без review:

- repository/object names;
- cluster/namespace identifiers;
- command output;
- SQL results;
- customer paths;
- topology/timing details.
