# Providers

Provider adapter читает metadata и формирует restore plan, но не меняет native
backup format.

## Общие поля

| Поле | Назначение |
| --- | --- |
| `provider.type` | `wal-g`, `barman`, `pgbackrest` или `pg_probackup`. |
| `provider.binary` | Trusted executable; если не задан, используется native имя из `PATH`. Для deployment указывайте absolute path. |
| `provider.env` | Дополнительный environment provider process. Credentials предпочтительно получать из deployment secret mechanism. |
| `provider.work_dir` | Process working directory; это не disposable `target.work_dir`. |
| `provider.timeout` | Deadline catalog и обычных checks; default `30m`. |
| `provider.redact_values` | Дополнительные literal redactions. Сам config с такими значениями sensitive и не является credential store. |

Provider identity задается отдельными полями: `server` и optional
`config_path` для Barman; `stanza`, optional `config_path` и `repo` для
pgBackRest; обязательный `backup_dir` и optional `instance` для pg_probackup.

## WAL-G

Инструмент получает список резервных копий командой `backup-list --detail --json`.
Доступ к хранилищу и его адрес задаются через окружение WAL-G.

Для полной проверки восстановления включите `provider.wal_verify.enabled`
и установите `provider.wal_verify.scope` в `selected_backup`. По умолчанию
проверка WAL отключена. Без неё запуск остановится на этапе
`catalog_validation` до подготовки каталога восстановления.

Режим `current_cluster` проверяет WAL относительно текущего исходного
кластера. Он не подтверждает непрерывность WAL для выбранной копии.

## Barman

- профиль: `modern_json`;
- catalog и selected-backup validation используют JSON-capable commands;
- restore plan использует современный `barman restore` protocol;
- `provider.server` является обязательной immutable identity.

Protocol admission и field validation различаются: допустимый command range не
означает, что каждая версия в нем была проверена реальным drill.

Expensive `barman generate-manifest` и `verify-backup` включаются отдельно через
`provider.barman_generate_manifest.enabled` и
`provider.barman_verify_backup.enabled`; default для обоих `false`.

Проверка modern-профиля всегда вызывает `check`, `check-backup`, затем
`show-backup`. `check` может обращаться к PostgreSQL и SSH-адресам из
конфигурации Barman. `check-backup` сохраняет статус резервной копии; это не
read-only чтение каталога. Если включён `generate-manifest`, он также пишет
в выбранную копию. До запуска согласуйте эти права с владельцем хранилища.
См. [проверки Barman](https://docs.pgbarman.org/release/3.13.2/user_guide/commands.html#barman-check)
и [обновление статуса копии](https://docs.pgbarman.org/release/3.10.1/#check-backup).

## pgBackRest

- catalog и metadata: `info --output=json`;
- provider validation может использовать `check` с явными options;
- restore plan передает canonical recovery target через pgBackRest;
- stanza и repository options должны принадлежать проверяемому deployment.

`provider.pgbackrest_check.enabled` и `provider.pgbackrest_verify.enabled`
по умолчанию `false`: эти команды могут читать большой объем repository data,
а `check` в некоторых конфигурациях взаимодействует с source PostgreSQL.
При включенном `pgbackrest_verify` preflight требует pgBackRest `>=2.55.0`,
поскольку только этот feature использует selective `verify --set`.

## pg_probackup

- catalog: JSON `show` output;
- instance и backup directory входят в provider identity;
- restore и validation используют pg_probackup native commands;
- version/topology claims ограничиваются retained compatibility cells.

Полная validation selected chain включается через
`provider.pg_probackup_validate.enabled`; default `false`. WAL validation,
skip block validation и thread count остаются явными options этой секции.

Native-команде `validate` нужно создавать файлы блокировок и обновлять
метаданные, в том числе статус, резервных копий выбранной цепочки. Read-only
mount каталога может позволять `show`, но не validation. Согласуйте эти записи
с владельцем хранилища; не отключайте проверку цепочки и не меняйте владельца
хранилища ради обхода ошибки прав. Native restore тоже может выполнять validation.

## Общие правила

1. Указывайте абсолютный trusted path к provider binary.
2. Не подменяйте version output wrapper-скриптом.
3. Запускайте `doctor` под тем же identity/environment, что и scheduled run.
4. Catalog discovery должен быть read-only для source data.
5. Provider success не заменяет PostgreSQL probes и cleanup evidence.
6. Не смешивайте credentials или repository paths разных clusters в одном
   config.

Доступ к каталогу не доказывает наличие прав на все операции провайдера.
Разделяйте доступ к данным backup/WAL и к метаданным, блокировкам, логам и
кешу провайдера. [Границы deployment](operations/deployment.md) относятся ко
всем этим путям: pgdrill не выдаёт права автоматически и не откатывает
изменения native-метаданных при очистке target.
