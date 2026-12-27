# CLI reference

Текущая command surface приведена ниже. Это обзор команд, а не полный список
flags; authoritative help для установленной версии доступен через
`pgdrill <command> -h`.

<!-- public-cli-surface:start -->
```text
pgdrill run
pgdrill doctor
pgdrill version
pgdrill sample-config
pgdrill explain
pgdrill catalog list
pgdrill barman legacy-handoff
pgdrill target manifest
pgdrill target verify
pgdrill plan validate
pgdrill plan show
pgdrill history list
pgdrill history show
pgdrill history import
pgdrill history verify
pgdrill history migrate
pgdrill history prune
pgdrill artifact verify
pgdrill artifact gc
pgdrill attempt reconcile
pgdrill attempt recover
pgdrill state inspect
pgdrill archive digest
pgdrill archive snapshot
pgdrill marker probe
pgdrill report show
pgdrill report archive
pgdrill report objects
pgdrill report freshness
pgdrill report metrics
```
<!-- public-cli-surface:end -->

## Общие conventions

- config commands принимают aliases `-f` и `-config`; planner принимает `-f`
  и `-file` для fleet file;
- duration использует Go syntax: `15s`, `20m`, `6h`;
- JSON предназначен для automation, text для operator review;
- exit `0` означает успешное выполнение команды, но для drill automation
  дополнительно проверяет terminal report;
- exit `1` означает operational/validation/recovery failure;
- exit `2` означает invalid CLI usage;
- exit `130` означает interruption/canceled context.

## state inspect

```text
pgdrill state inspect \
  [-controller <absolute-state-directory>] \
  [-executor <absolute-journal-directory>] \
  [-format text|json] [-timeout 30s] \
  [-limit 100] [-after-claim <claim-id>]
```

Читает существующие offline-метаданные control plane без создания, миграции
или исправления состояния. Нужен хотя бы один источник. Параметры страниц
требуют `-executor`; размер страницы от 1 до 1000. Timeout охватывает всю
инспекцию, включая ожидание блокировки. Его истечение возвращает `1`,
прерывание возвращает `130`. Код `0` означает, что метаданные прошли проверку,
а не что PostgreSQL восстановим или target безопасен. Предварительные условия,
значение полей и действия при отказе описаны в
[процедуре диагностики](../operations/state-inspection.md). Команда не нужна
для обычного CLI drill, не устанавливает и не запускает controller.

## version, sample-config и explain

```text
pgdrill version
pgdrill sample-config [-provider wal-g|barman|pgbackrest|pg_probackup] [-output <new-file>]
pgdrill explain
```

`version` печатает версию, встроенные commit и дату. `explain` кратко
описывает каноническую модель. `sample-config` по умолчанию выбирает WAL-G
и выводит YAML в stdout. `-output` создаёт приватный файл (Unix mode `0600`)
в существующем каталоге, отказывая для любого существующего пути, включая
символические ссылки. `-output -` сохраняет вывод в stdout. Эти команды не
обращаются к хранилищу резервных копий и не создают цель восстановления.

Шаблоны включают проверку выбранного backup, не все необязательные проверки;
см. [конфигурацию](../configuration.md). До `doctor` проверьте пути, роль и
базу PostgreSQL, проверки и лимиты. Ошибка записи может оставить неполный
приватный файл. Ошибка вывода подтверждения после создания не удаляет файл
и сообщается явно. Для старой сборки проверяйте наличие флагов в
`sample-config -h`.

## run

```text
pgdrill run -f <config> \
  [-run-id <logical-id>] \
  [-attempt-id <unique-id>] \
  [-history-dir <path>]
```

Выполняет local physical drill. Это mutating command.
Без явных ID каждый вызов получает новые идентификаторы run и attempt.
Ошибки конфигурации и подготовки могут возникнуть до создания попытки:
они не заменяют прежний отчёт и не создают новую запись истории. Сопоставьте
ID сводки и отчёта до приёмки результата по расписанию. См.
[расписание](../operations/scheduling.md).

## doctor

```text
pgdrill doctor -f <config> [-format text|json] [-timeout 15s]
```

Проверяет config и executable versions. Не читает backup catalog и не создает
target.

Текстовый вывод показывает границы проверки и следующий шаг. Для локальной
цели после успешного preflight нужно проверить каталог backup, а не сразу
запускать восстановление. Для Kubernetes проверка клиента не подтверждает
доступ к кластеру и корректность ресурсов восстановления. При ошибках проверьте
пути исполняемых файлов, права и допустимые версии, затем повторите preflight.

## catalog list

```text
pgdrill catalog list -f <config> [-format text|json] [-evidence]
```

Читает и проверяет каталог провайдера, не выбирая резервную копию и не запуская
восстановление. Неверный `-format` отклоняется до чтения конфигурации и обращения
к провайдеру. Текстовый вывод содержит число найденных и доступных копий и
границы проверки: корректный пустой каталог означает успешное чтение, а не
успешное восстановление.

`-evidence` добавляет данные выполнения команд в успешный JSON-результат. При
ошибке чтения или проверки каталога stdout пуст, а исходная ошибка и подсказки
выводятся в stderr, в том числе с `-format json -evidence`. Частичный каталог
и JSON-объект ошибки не формируются. Коды завершения: `0` для успешного вывода,
`1` для ошибки, `2` для ошибки аргументов и `130` при прерывании чтения. См.
[диагностику каталога](../operations/troubleshooting.md).

## barman legacy-handoff

```text
pgdrill barman legacy-handoff \
  -recovery-info <path> \
  [-format text|json]
```

Read-only parser одного regular `.barman-recover.info`. Не запускает Barman,
SSH, unzip или restore.

## target manifest

```text
pgdrill target manifest -f <config> \
  [-drill-id <id>] \
  [-discover]
```

Строит CNPG manifests без создания resources. `-discover` разрешает read-only
поиск отсутствующих backup/image values через `kubectl`.

## target verify

```text
pgdrill target verify -f <config> \
  -confirm-create \
  [-drill-id <id>] \
  [-attempt-id <id>] \
  [-discover] \
  [-history-dir <path>]
```

Создает ownership-scoped Kubernetes resources и применяет настроенную cleanup
policy. Без `-confirm-create` mutation запрещена.

## plan

```text
pgdrill plan validate -f <fleet.yaml>
pgdrill plan show -f <fleet.yaml> [-format text|json]
```

Daemon-free planner только валидирует inventory и компилирует immutable plan.
Он не выполняет restore.

## history

```text
pgdrill history list -store <path> [-limit 50] [-format text|json]
pgdrill history show -store <path> [-attempt-id <id>] [-format text|json] <run-id>
pgdrill history import -store <path> <report.json>
pgdrill history verify -store <path> [-format text|json]
```

`import` сначала читает и валидирует terminal report, затем сохраняет его в
history. Он не выполняет restore и не переписывает существующий attempt.

`list` возвращает ограниченный список от новых попыток к старым, а не все
вызовы планировщика. Пустая история не доказывает исправность расписания.
`show -attempt-id` выбирает конкретную попытку; текстовое пояснение использует
тот же записанный статус и политики, что и `report show`. Успешное чтение не
означает успешный drill. Неверный формат list/show отклоняется до доступа к истории.

`list` и `show` читают сохранённое состояние, а не проверяют, работает ли
исполнитель. При запуске с `run -history-dir` команда `show` может показывать
события этапов до сохранения итогового отчёта. Во время долгой команды новое
событие может появиться только после завершения этапа. Отсутствие отчёта не
подтверждает восстановление или очистку, даже если последнее событие имеет
тип `run_finished` и статус `passed`.

При наличии итогового отчёта для каждой попытки показаны её сборка,
провайдер, резервная копия, целевое окружение, цель и время подтверждения
восстановления. Таблица политик содержит признаки обязательности, лимиты и
наблюдения с теми же основаниями и сообщениями, что и `report show`.
Отсутствующие данные не подставляются из других попыток.

Migration из документированного pre-GA store также двухфазна:

```text
pgdrill history migrate -store <legacy-path> \
  -destination <stable-path> \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

Без `-confirm` команда строит copy-on-migrate plan. Source store остается
rollback state и не изменяется.

Prune является двухфазным:

```text
pgdrill history prune -store <path> \
  -before <RFC3339> \
  [-keep-latest 1] \
  [-include-audit] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

Без `-confirm` команда печатает plan и ничего не удаляет.

## artifact

```text
pgdrill artifact verify \
  -store <path> \
  -history-store <path> \
  [-uri-base <relative-base>] \
  [-format text|json]
```

```text
pgdrill artifact gc \
  -store <path> \
  -history-store <path> \
  -before <RFC3339> \
  [-uri-base <relative-base>] \
  [-include-audit] \
  [-include-legacy] \
  [-include-temporary] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

GC без `-confirm` является read-only plan.

## attempt reconcile

```text
pgdrill attempt reconcile -report <report.json> \
  -run-id <id> -attempt-id <id> -history-store <path> \
  [-checkpoint-dir <path>] [-confirm sha256:<digest>] [-format text|json]
```

Проверьте план и повторите команду с `-confirm` и его digest.
Для попытки v3 без истории замените `-history-store <path>` на
`-spec-digest sha256:<digest>`. По журналу можно восстановить отсутствующий
файл, дописать исходное событие и сохранить отчёт в истории. Существующий
файл сохраняется. Если путь занят другой попыткой и фаза осталась `decided`,
укажите свободный путь и исходный `-checkpoint-dir`. Для v2 нужен исходный
отчёт. Операции с базой повторно не выполняются.

## attempt recover

```text
pgdrill attempt recover -f <config> \
  -run-id <id> \
  -attempt-id <id> \
  -history-store <path> \
  [-history-dir <same-path>] \
  [-checkpoint-dir <path>] \
  [-confirm-executor-stopped] \
  [-confirm sha256:<digest>] \
  [-format text|json]
```

Первый вызов строит plan. Apply требует exact digest и explicit assertion, что
оригинальный executor остановлен.

## report

```text
pgdrill report show [-format text|json] <report.json>
pgdrill report metrics [-format prometheus] <report.json>
```

Consumer сначала валидирует report schema/consistency и только затем выводит
human view или metrics.

Для `history` commands `-store` может быть опущен: путь разрешается из
`PGDRILL_HISTORY_DIR`, затем `XDG_STATE_HOME`, затем
`~/.local/state/pgdrill/history`. В operational automation рекомендуется
передавать explicit `-store`. Для `attempt recover` history path всегда должен
быть задан явно через `-history-store`; `-history-dir` является alias и при
одновременной передаче должен указывать тот же path.


## Содержимое архива

```text
pgdrill archive digest -source DIR
pgdrill archive snapshot -source DIR -destination DIR -digest SHA256 -max-bytes N
pgdrill report archive -report-digest SHA256 -digest SHA256 REPORT
```

Используйте отдельный полный снимок WAL-G FILE на файловой системе Linux, смонтированной только для чтения. Задайте в `provider.archive_content_digest` эталон, сохранённый вне архива. Проверка отчёта требует успешного восстановления и совпадения обеих проверок с эталоном.

## Проверка маркера источника

```text
pgdrill marker probe -receipt FILE
pgdrill report freshness -report-digest SHA256 -receipt FILE -max-age DURATION -max-clock-skew DURATION REPORT
```

Сохраните квитанцию после фиксации записи на источнике отдельно от архива.
Добавьте сгенерированный SQL первым в список проверок. Для успешного локального
восстановления WAL-G вторая команда сверяет запись с исходной квитанцией.
К возрасту маркера на старте прибавляется заданный предел расхождения часов.
При превышении лимита доказательство не выдаётся. Маркер подтверждает одну
запись и не меняет вердикт RPO.

### S3 VersionId

```text
pgdrill run -f drill.yaml -object-inventory inventory.json -object-receipt receipt.json
pgdrill report objects -inventory inventory.json (-receipt receipt.json | -report-digest SHA256) report.json
```

Укажите независимо сохранённый SHA-256 инвентаря в `provider.object_inventory_digest`
и задайте `provider.env.WALG_S3_PREFIX`. Требуется отдельное сетевое пространство
имён. Локальный шлюз на порту 18765 не проверяет клиента. Для приватного
хранилища нужен доверенный посредник, который подпишет запросы к S3.
Квитанция подтверждает полные передачи объектов, включая повторы.


Для проверки нужен независимо сохранённый digest окончательного отчёта
(`sha256:` и 64 строчные шестнадцатеричные цифры). Для objects укажите
либо исходную квитанцию, либо этот digest. Во втором случае команда заново
выдаст квитанцию. Сохраните эталон при завершении попытки. Хеш проверяемого
файла сам по себе не подтверждает решение журнала. Даже изменение отступов
нарушает проверку. Эталон источника храните отдельно.
