# Жизненный цикл drill

## Gates до mutation

### 1. Package verification

До запуска проверяются detached checksum архива, version и commit из
`pgdrill version`. Проверка должна использовать checksum из того же
versioned release directory.

### 2. Config loading

Strict decoder и semantic validation отклоняют unknown или неприменимые fields.

### 3. Doctor

`doctor` запускает bounded version probes для обязательных executables. Он не
читает catalog и не создает target.

### 4. Catalog discovery

Provider CLI читает реальные backup metadata. pgdrill нормализует catalog и
выбирает backup по явной strategy.

## Mutation lifecycle

```text
validate selected backup
          |
          v
prepare owned target
          |
          v
execute restore plan
          |
          v
start restored PostgreSQL
          |
          v
prove recovery target and run post-restore probes
          |
          v
stop PostgreSQL and apply configured cleanup
          |
          v
evaluate policy and persist terminal report
```

Каждая mutation имеет operation checkpoint. Intent сохраняется до side effect,
terminal state сохраняется после наблюдаемого результата. Это позволяет
отличить «команда не запускалась», «результат неизвестен» и «операция доказанно
завершилась».

## Failure semantics

- `failed` означает продемонстрированную ошибку operation, probe или policy.
- `aborted` означает interruption/cancellation с сохраненным boundary.
- `unknown` означает, что обязательное доказательство получить не удалось.
- отсутствие terminal report не является success независимо от exit code
  scheduler.

Cleanup остается обязательной стадией после большинства failures. Ошибка
cleanup не скрывается первоначальной ошибкой restore.

## Interrupted attempt

После executor loss нельзя просто повторить run с тем же attempt ID. Сначала:

1. доказать, что исходный executor и его process group остановлены;
2. построить read-only recovery plan;
3. проверить identity и digest;
4. применить exact plan с `-confirm`;
5. сохранить reconciliation evidence.

Команда `attempt recover` не создает вымышленный successful drill report.
