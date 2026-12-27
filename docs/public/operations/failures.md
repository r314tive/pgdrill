# Failures, cleanup и interruption

## Первое правило

Остановитесь на первой доказанной ошибке и сохраните evidence. Не превращайте
failure в pass ручным удалением path, подменой output или отключением required
policy.

## Что сохранить

- UTC start/failure time;
- `pgdrill version`;
- run ID и attempt ID;
- config/spec digest;
- process exit code;
- terminal stdout/stderr;
- report path;
- history/checkpoint/artifact paths;
- filesystem/process/provider observations;
- cleanup status.

Перед передачей выполните redaction.

## Cleanup failure

Отсутствие PostgreSQL process не доказывает, что target можно удалить. Нужно
проверить ownership marker, attempt identity, checkpoints, mounts, symlinks и
process group.

Нельзя:

- выполнять `rm -rf` по guessed path;
- удалять directory, принадлежащую live PostgreSQL;
- повторно запускать тот же attempt поверх unknown mutation;
- вручную менять checkpoints;
- считать первоначальный restore pass, если cleanup required и failed.

## Interrupted attempt recovery

Сначала получить read-only plan:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-store /var/lib/pgdrill/history \
  -format json
```

До apply независимо докажите, что исходный executor и его process group
остановлены. Затем повторите команду с двумя confirmations:

```sh
pgdrill attempt recover \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id cluster-a-20260818 \
  -attempt-id cluster-a-20260818-a1 \
  -history-store /var/lib/pgdrill/history \
  -confirm-executor-stopped \
  -confirm 'sha256:<reviewed-plan-digest>'
```

Если config, identity, checkpoints или target изменились, старый digest не
должен применяться. Постройте новый plan и начните review заново.

## Missing backup или WAL

Это operational failure с конкретной stage, а не причина менять retention во
время drill без согласования. Сохраните:

- selected backup identity;
- requested recovery point;
- последний доступный/примененный WAL;
- provider error;
- retention observation;
- время обнаружения.

## Неизвестный terminal state

Если executor исчез до terminal report:

- не создавайте report вручную;
- не интерпретируйте scheduler timeout как cleanup success;
- не запускайте новый attempt в тот же target;
- используйте durable checkpoints и `attempt recover`.
