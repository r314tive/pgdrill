# Restore targets

## Local target

`pgdrill run` использует только `target.type: local`.

Local target:

- создает attempt-owned work directory;
- выполняет provider restore steps;
- запускает PostgreSQL с fail-closed local runtime overrides;
- выполняет probes;
- останавливает только процесс, identity которого связан с attempt;
- удаляет только target с корректным ownership marker, если removal включен;
- при removal проверяет отсутствие target после cleanup.

| Поле | Default | Назначение |
| --- | ---: | --- |
| `work_dir` | required | Exclusive disposable root для `pgdrill run`. |
| `postgres_binary` / `psql_binary` | `postgres` / `psql` | Server и SQL client для восстановленного instance. |
| `postgres_port` | `0` | Автоматический loopback port; explicit value должен быть `1..65535`. |
| `startup_timeout` / `shutdown_timeout` | `30s` / `10s` | Bounded startup и owned-process shutdown. |
| `env` | empty | Дополнительный environment local target commands. |
| `remove_work_dir` | `false` | При `true` удалить и доказать отсутствие owned work directory. |

### После проверки

При успешном cleanup процесс восстановленного PostgreSQL останавливается
независимо от значения `remove_work_dir`. `false` сохраняет файлы для изучения,
а не работающую базу.
Это не режим передачи замещающего сервера в эксплуатацию. Для сохранённых
данных назначьте срок хранения и ответственного за удаление; следующему drill
нужен новый или пустой рабочий каталог.

Не запускайте сохранённые данные через `pg_ctl` как продолжение drill.
Описанные ниже защитные настройки применяются при запуске процесса, а не
сохраняются как конфигурация отдельного сервиса. В файлах могут оставаться
настройки исходного сервера; повторный запуск требует отдельной проверки
конфигурации и изоляции.

### Local PostgreSQL hardening

Local target переопределяет унаследованные настройки `data_directory`,
network listeners и sockets, archive output и recovery hooks, upstream
replication, logical-replication workers, autovacuum, preload- и JIT-библиотек,
TLS hooks, authentication files, logging и external PID file. Private
attempt-owned HBA и identity files заменяют восстановленные authentication
rules; HBA доверяет только loopback TCP. Provider-owned `restore_command`
сохраняется, поскольку без него невозможен WAL recovery. Versioned connection
URI всех встроенных probes очищает database- и role-level session preload
libraries и выбор temporary tablespace. Укажите в `target.env.PGUSER` и, если
нужно, `target.env.PGDATABASE` роль и базу, которые существуют в восстановленном
кластере. Recovery-proof SQL квалифицирует системные функции через `pg_catalog`,
поэтому восстановленный `search_path` не может их подменить. Перед запуском
target проверяет bounded regular `PG_VERSION`: поддерживается major 12 и
новее. Для PostgreSQL 12–15 дополнительно очищается `promote_trigger_file`; в
PostgreSQL 16 этот параметр удалён и поэтому не передаётся. Фактический major
сохраняется в runtime evidence.

Это не host sandbox. WAL replay может следовать восстановленным tablespace- или
`pg_wal`-ссылкам, а extensions, provider commands и custom SQL могут
использовать filesystem и network privileges worker-а. Используйте отдельный
непривилегированный container, VM или worker без production mounts и
credentials и разрешайте egress только к проверенным dependencies. Loopback
TCP и ownership marker не изолируют restore от других workloads того же host.
Поскольку generated HBA использует loopback trust, другой процесс на shared
worker может подключиться от имени существующей database role.

### Запрещенные пути

Не используйте как `work_dir`:

- live `PGDATA`;
- backup repository;
- `/`, `/var`, `/var/lib/postgresql` или другой shared parent;
- NFS directory, одновременно используемую другим restore;
- symlink на не принадлежащий attempt path;
- report/history directory.

## CloudNativePG target

CNPG имеет отдельный guarded workflow:

```sh
pgdrill target manifest -f cnpg.yaml -drill-id review-001

pgdrill target verify \
  -f cnpg.yaml \
  -drill-id review-001 \
  -attempt-id review-001-a1 \
  -confirm-create
```

`target manifest` только строит manifests. `target verify` после explicit
confirmation создает ownership-scoped resources, наблюдает recovery, запускает
probes и выполняет configured cleanup owned verify target.

### Kubernetes connection и cleanup

| Поле | Default | Назначение |
| --- | ---: | --- |
| `target.kubernetes.namespace` | current kubectl namespace | Namespace source и verify cluster; в automation задавайте явно. |
| `target.kubernetes.kubeconfig` / `target.kubernetes.context` | kubectl defaults | Optional explicit Kubernetes identity. |
| `target.kubernetes.kubectl_binary` | `kubectl` | Текущий compatibility transport. |
| `target.kubernetes.command_timeout` / `wait_timeout` / `poll_interval` | `2m` / `2h` / `5s` | Bounded command и readiness polling. |
| `target.kubernetes.cleanup_on_fail` | `false` | Cleanup owned resources после startup failure или ambiguous create. |
| `target.kubernetes.cleanup_pvc` | `false` | Explicit PVC deletion и absence proof после Cluster deletion. |
| `target.kubernetes.capture_logs` | `false` | Bounded diagnostics на failure и destroy. |
| `target.kubernetes.events_tail` / `postgres_log_tail` | `0` | Zero не добавляет native tail option; задайте явные bounds. |

### CNPG manifest

`target.cnpg.source_cluster` обязателен. Без `-discover` также нужны
`target.cnpg.backup_name` и `target.cnpg.image_name`.
`target.cnpg.verify_cluster_name` можно не задавать: engine сформирует
attempt-scoped DNS-safe имя.

| Поле | Default |
| --- | ---: |
| `target.cnpg.storage_size` / `target.cnpg.storage_class` | `10Gi` / unset |
| `target.cnpg.cpu_request` / `target.cnpg.memory_request` | `200m` / `512Mi` |
| `target.cnpg.cpu_limit` / `target.cnpg.memory_limit` | unset |
| `target.cnpg.node_label_key` / `target.cnpg.node_label_value` | unset; задаются только вместе |

`target.cnpg.recovery_method` по умолчанию равен `backup_resource`. Для `plugin` нужны
exact backup ID и plugin source parameters; `-discover` может разрешить их
read-only из source Backup/Cluster, после чего explicit values cross-check-ятся.

`target.kubernetes.cleanup_pvc: false` не является retention guarantee: Cluster deletion,
CloudNativePG, Kubernetes garbage collection или storage policy всё равно могут
удалить PVC.

Нельзя считать CNPG cluster с совпадающим именем принадлежащим pgdrill без
ожидаемых ownership labels/identity.

## Container target

`container` существует как canonical type для будущего implementation, но не
является executable restore target. Наличие OCI image pgdrill не меняет эту
границу.

## Target acceptance

До первого run подтвердите:

- capacity;
- ownership и filesystem permissions;
- PostgreSQL binary compatibility;
- свободный port/runtime namespace;
- отсутствие shared application data;
- cleanup и interruption procedure;
- durable report path вне target.
