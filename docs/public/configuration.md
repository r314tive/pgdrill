# Конфигурация

pgdrill принимает strict YAML или JSON. Unknown fields, лишние документы,
duplicate JSON members и неприменимые параметры отклоняются до обращения к
repository или target.

Длительности задаются скалярными значениями, например `30s`, `20m` или `6h`;
объекты и списки отклоняются. Null и пустое значение означают ноль: для timeout
операции используется значение по умолчанию, а необязательные ограничения
RTO/RPO и возраста backup отключаются. Если эти ограничения нужны, задайте
явные ненулевые длительности в policy.

## Создание начальной конфигурации

```sh
pgdrill sample-config -provider pgbackrest -output ./pgdrill.yaml
```

Выберите `wal-g` (по умолчанию), `barman`, `pgbackrest` или `pg_probackup`.
`-output` создаёт приватный файл в существующем каталоге, не перезаписывая
никакой существующий путь, в том числе символическую ссылку. Без этого флага
или с `-output -` YAML выводится в stdout. Команда не запускает провайдеры
и не создаёт цель восстановления. Проверьте `sample-config -h`: в старых
архивах этих флагов может не быть.

| Провайдер | Настройки хранилища для проверки | Проверка выбранного backup |
| --- | --- | --- |
| `wal-g` | `provider.env.WALG_FILE_PREFIX` или нативные настройки провайдера | `wal_verify`, scope `selected_backup` |
| `barman` | `provider.config_path`, `provider.server` | Встроенная проверка идентичности и статуса через modern `show-backup` |
| `pgbackrest` | `provider.config_path`, `provider.stanza`, `provider.repo` | `pgbackrest_verify` для выбранного backup set |
| `pg_probackup` | `provider.backup_dir`, `provider.instance` | `pg_probackup_validate` без пропуска проверки блоков |

Шаблоны включают проверку выбранного backup, необходимую текущему engine.
Barman также выполняет стандартные `check` и `check-backup`; создание и
проверка манифеста в шаблоне не включены. Для pgBackRest не включён `check`,
который может обращаться к исходному PostgreSQL. Значения по умолчанию для
существующих конфигураций не меняются. Эти проверки могут читать значительный
объём хранилища при `run`, но никогда при `sample-config`.

До запуска замените пути, `target.env.PGUSER` и `PGDATABASE` (изначально оба
`postgres`), проверки и примерные лимиты policy. `select true` проверяет только
выполнение SQL, не корректность приложения. Относительные пути разрешаются
от рабочего каталога процесса, не от каталога файла конфигурации. Для заданий
по расписанию используйте абсолютные пути. Ошибка записи может оставить
неполный приватный файл: проверьте его перед повтором. Автоматической
перезаписи нет.

## Структура

```yaml
cluster:
  name: production-main

provider:
  type: wal-g
  timeout: 30m
  wal_verify:
    enabled: true
    scope: selected_backup
  env:
    WALG_FILE_PREFIX: /backups/postgresql/production-main

target:
  type: local
  work_dir: /var/lib/pgdrill/work/production-main
  remove_work_dir: true
  env:
    PGUSER: postgres
    PGDATABASE: postgres

restore:
  timeout: 6h
  verify_backup:
    enabled: false

recovery:
  target: latest

policy:
  maximum_rto: 2h
  maximum_backup_age: 24h
  require_recovery_target: true
  require_cleanup: true

probes:
  - type: pg_isready
    timeout: 10s
  - type: sql
    name: boolean_smoke
    query: "select true"
    expect_true: true
    timeout: 10s

report:
  format: json
  path: /var/lib/pgdrill/reports/production-main/current.json
```

Это демонстрация структуры, а не готовый production config.

## Cluster

`cluster.name` задает устойчивую логическую identity источника. Не используйте
случайное имя на каждом запуске: оно входит в evidence и сравнение истории.

## Provider

`provider.type` выбирает один adapter: `wal-g`, `barman`, `pgbackrest` или
`pg_probackup`. Provider-specific fields и executable paths описаны в
[Providers](providers.md).

Credentials не следует помещать в YAML. Используйте environment, mounted
secret, workload identity или уже настроенный provider credential file. Любая
переменная, попадающая в execution environment, должна иметь минимальный scope.

## Backup selection и recovery target

Selection отвечает на вопрос «из какого base backup начинать», а recovery
target - «до какой точки применять recovery».

Canonical model включает:

- `latest`;
- `immediate`;
- timestamp в RFC3339 с timezone;
- LSN;
- XID;
- named restore point;
- optional timeline и inclusive parameters там, где они применимы.

Local adapters проверяют применимость target до mutation. CloudNativePG path
сейчас принимает только plain `latest`; другие targets отклоняются до создания
Kubernetes resources. Наличие target type в canonical model не является field
compatibility claim для каждой provider/version комбинации.

PITR требует не только подходящего base backup, но и доступной непрерывной WAL
цепочки. Catalog metadata сама по себе это не доказывает.

## Target

Для `pgdrill run` используется `target.type: local`. `work_dir` должен быть
отдельным и disposable. Local target проверяет ownership marker, symlinks,
permissions и process identity. При `remove_work_dir: true` он также требует
подтвержденного удаления owned work directory; при `false` cleanup contract
останавливает PostgreSQL, но может сохранить directory для инспекции.

CloudNativePG использует отдельные `target manifest` и `target verify`, а не
local `run`. Подробнее: [Restore targets](targets.md).

Local `run` заменяет восстановленные authentication rules на attempt-owned HBA,
который доверяет только loopback. Укажите в `target.env.PGUSER` и, если нужно,
`target.env.PGDATABASE` существующие в восстановленном кластере роль и базу.
Recovery proof и все встроенные probes используют один versioned connection
URI; пароль для этого local trust path не требуется.

## Timeouts

Задавайте timeouts по операциям, а не один бесконечный внешний timeout:

- provider catalog и validation;
- restore;
- PostgreSQL startup;
- каждый probe;
- cleanup/finalization;
- scheduler deadline, который должен быть длиннее внутреннего lifecycle.

Timeout означает failure/aborted evidence, а не разрешение считать операцию
завершенной в фоне.

## Probes

Минимальный набор обычно включает readiness и хотя бы одну проверку данных.
Доступны `pg_isready`, SQL assertion, `pg_amcheck` и `pg_dump` profiles.
Проверяйте стоимость probes на representative volume.

## Policy

Policy превращает измерения в explicit verdicts:

- maximum RTO;
- maximum RPO;
- maximum backup age;
- required recovery target proof;
- required cleanup proof.

Missing measurement дает `unknown`, а не автоматически `passed`.

## Report

Report path должен быть private, durable и находиться вне `work_dir`.
Повторяющиеся runs должны использовать историю или внешнее immutable storage,
иначе `current.json` заменит предыдущий terminal report.

## Проверка перед запуском

```sh
pgdrill doctor -f /etc/pgdrill/cluster-a.yaml -format json
pgdrill catalog list -f /etc/pgdrill/cluster-a.yaml -format json
```

Не используйте успешный YAML parse как единственный config gate: `doctor`
проверяет еще semantic и executable-version contracts.
