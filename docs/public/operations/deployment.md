# Deployment и security boundary

## Dedicated identity

Создайте отдельного пользователя без доступа к source `PGDATA` и без общего
root shell. Он должен иметь только:

| Resource | Доступ |
| --- | --- |
| Данные backup и WAL | Чтение для выбранных операций провайдера. |
| Метаданные, блокировки, логи и кеш провайдера | Ограниченные права записи, если их требует native validation или restore; см. [требования провайдеров](../providers.md). |
| Исходный PostgreSQL | Для repository-only операций доступ не нужен; подключения для native-проверок согласуются отдельно. |
| Provider/PostgreSQL binaries | Execute. |
| Work root | Create/read/write/delete owned target. |
| Report/history/artifact roots | Private read/write. |
| Kubernetes | Только scoped operations над owned verify resources. |

Не добавляйте пользователя pgdrill в `postgres`, `docker` или broad sudo group
без отдельного review: такие группы часто эквивалентны root или доступу к live
data.

## Filesystem layout

```text
/etc/pgdrill/
  cluster-a.yaml
/var/lib/pgdrill/
  work/cluster-a/
  reports/cluster-a/
    current.json
    current.json.checkpoints/
    current.json.artifacts/
  history/
```

Каталоги work и reports каждого кластера, а также хранилище history должны
принадлежать пользователю исполнения и иметь mode `0700`.
[Инструкция первого запуска](../first-drill.md) создаёт
`/etc/pgdrill` с владельцем `root:pgdrill` и mode `0750`, а конфигурацию с
владельцем `root:pgdrill` и mode `0640`: worker читает утверждённый файл, но не
может его менять. Если конфигурацией управляет сам пользователь исполнения,
файл должен принадлежать ему и иметь mode `0600`. Файл `root:root` с mode
`0600` worker прочитать не сможет. Бинарник принадлежит root, mode `0755`.

Путь отчёта находится вне work root. Checkpoints располагаются рядом с отчётом;
каталог artifacts используется при настроенном хранилище артефактов. Отдельный
`/var/lib/pgdrill/artifacts` автоматически не выбирается.

## Secret handling

Предпочтительный порядок:

1. workload identity/provider-native role;
2. mounted secret с минимальными правами;
3. приватный environment file для выбранного способа запуска;
4. static credential file, если provider не поддерживает более безопасный
   механизм.

В [systemd-примере](scheduling.md) `EnvironmentFile` принадлежит root и имеет
mode `0600`. Системный менеджер читает его до запуска непривилегированного
процесса; самому worker доступ на чтение этого файла не нужен. Если файл читает
worker напрямую, он должен быть доступен его пользователю. Не исполняйте
systemd environment file через shell-команду `source`.

Команды провайдера, восстановленный PostgreSQL и probes работают в одной
доверенной среде worker-а. Не считайте credentials провайдера изолированными
от восстановленного кода. Согласуйте только тот доступ, которым может обладать
вся эта среда; если он слишком широк, измените deployment до запуска drill.

Не помещайте secrets в:

- command-line arguments;
- YAML, который отправляется на review;
- shell history;
- systemd unit body;
- report/history;
- issue, email или chat.

## Network boundary

Разрешайте только необходимые направления:

- backup/object storage endpoint;
- provider metadata service, если нужен;
- восстановленный PostgreSQL на local/private interface;
- Kubernetes API для CNPG target;
- monitoring/evidence destination, если оно явно настроено.

Restored PostgreSQL не должен автоматически становиться доступным из
production network.

Local target принудительно использует loopback-only startup и отключает
унаследованные replication-, hook-, preload-, TLS-, logging-,
authentication-file- и automatic-worker side effects. Generated HBA доверяет
loopback, поэтому восстановленные LDAP, RADIUS, PAM и include rules не
используются. Provider `restore_command` намеренно сохраняется, а PostgreSQL всё
ещё может следовать восстановленным tablespace links или исполнять
extension/probe code. Обеспечьте границу worker-а на уровнях OS/container/VM и
сети: startup flags и loopback trust pgdrill её не заменяют.

## Capacity

Учитывайте отдельно:

- compressed backup size;
- restored data size;
- WAL staging/replay;
- provider temporary files;
- PostgreSQL temporary files;
- report/artifact retention;
- filesystem safety margin.

Не размещайте drill на root filesystem с небольшим остатком. Capacity error
должен завершать attempt, а не приводить к удалению чужих данных.

## Pre-deployment acceptance

- binary и checksum зафиксированы;
- execution identity не владеет source cluster;
- target path пустой, отдельный и правильно смонтирован;
- доступ к данным провайдера и необходимые записи метаданных/блокировок согласованы;
- report/history paths private и durable;
- secrets отсутствуют в config;
- timeouts конечны;
- cleanup ownership понятен;
- rollback сохраняет предыдущие binary/config;
- recovery claim утвержден владельцем PostgreSQL сервиса.
