# Probes и recovery policy

## Зачем нужны оба слоя

Probe получает факт о восстановленном PostgreSQL. Policy определяет, достаточно
ли набора фактов для recovery claim. Успешный `pg_isready` не заменяет data
checks, а быстрый restore не доказывает достижение нужной recovery point.

## Probes

### pg_isready

Проверяет, что restored server принимает PostgreSQL connection. Это readiness,
не проверка содержимого.

### SQL

SQL probe выполняет ограниченный query. При `expect_true: true` результат
должен быть boolean true, а не просто успешным statement.

Хорошие pilot assertions:

- существует ожидаемая schema/table;
- контрольная строка присутствует;
- business invariant возвращает true;
- replayed marker соответствует ожидаемой test fixture.

Не включайте sensitive row contents в query output/evidence.

### pg_amcheck

Проверяет выбранный structural scope. Он может быть дорогим на большом volume.
Определите mode и timeout явно и не заявляйте проверку объектов, которые probe
не охватывал.

### pg_dump

Schema/profile dump проверяет логический доступ к catalog и выбранному scope. Он
не является полноценным logical backup всего restored cluster, если config
задает только schema mode.

## Policy verdicts

| Verdict | Значение |
| --- | --- |
| `passed` | Требование доказано сохраненными observations. |
| `failed` | Наблюдение противоречит требованию. |
| `unknown` | Обязательного evidence недостаточно. |
| `not_configured` | Требование не входило в этот claim. |

Required `failed` или `unknown` делает terminal result неприемлемым.

## Limits

- `maximum_rto`: время до определенной usable recovery boundary;
- `maximum_rpo`: evidence-sensitive оценка recovery-point distance;
- `maximum_backup_age`: возраст выбранного base backup;
- `require_recovery_target`: обязательное доказательство requested point;
- `require_cleanup`: обязательное завершение configured cleanup contract.

Для RPO после подтверждения восстановления измеряем интервал от заданной
временной границы до начала проверки. Укажите время с точностью до микросекунды.
У остальных целей, включая `latest` и `immediate`, RPO остаётся `unknown`.
При заданном лимите это блокирует успех. Свежая копия может быть снята
с отстающей реплики.

Cleanup verdict учитывает target configuration. Например,
`remove_work_dir: false` может корректно оставить остановленный local work
directory; policy проверяет выполненный contract, а не всегда физическое
отсутствие directory.

## Проектирование probe profile

1. Начните с readiness и одной дешевой data assertion.
2. Добавляйте amcheck/dump только с измеренным cost.
3. Разделяйте required и diagnostic checks через документированный claim.
4. Используйте одинаковый profile для сравнимых runs.
5. Любое изменение probes меняет смысл результата и должно иметь новую config
   revision.
