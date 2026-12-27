# Расписание и обслуживание

Используйте отдельный Linux-хост и пользователя выполнения. До включения
расписания проведите два последовательных ручных восстановления и примите
результаты политик и очистки. Примеры ниже требуют systemd. Совместимость
бинарника со старым Linux не означает совместимость этих настроек service:
проверьте unit-файлы на целевом хосте.

## Определить результат конкретного запуска

`run-id` обозначает одно логическое задание, `attempt-id` — отдельную попытку
выполнения. Если флаги не переданы, CLI создаёт новые идентификаторы для каждого
вызова. Внешний планировщик может назначить один run ID заданию и новый
attempt ID каждому повтору. Не задавайте постоянные ID в периодическом unit.

Запускайте проверенную конфигурацию от пользователя выполнения с окружением
из [инструкции первого drill](../first-drill.md):

```sh
pgdrill run -f /etc/pgdrill/cluster-a.yaml -history-dir /var/lib/pgdrill/history
```

Проверьте код завершения и сводку до следующего запуска. Повторите только после
приёмки первого результата. Посмотрите сохранённые идентификаторы:

```sh
pgdrill history list -store /var/lib/pgdrill/history -limit 10
pgdrill history show -store /var/lib/pgdrill/history -attempt-id '<attempt-id>' '<run-id>'
pgdrill history verify -store /var/lib/pgdrill/history
```

Подставьте ID из сводки нужного вызова, а не произвольной последней успешной
строки. `history list` показывает ограниченный список от новых попыток к
старым, а не все вызовы планировщика. Ошибка конфигурации или подготовки может
возникнуть до создания попытки engine и не оставить новой записи истории.

`current.json` — заменяемый файл отчёта, а не гарантия свежести. После ранней
ошибки предыдущий отчёт может остаться без изменений. Сопоставьте его `id`,
`attempt_id`, `cluster`, `spec_digest` и время начала/завершения с ожидаемым
вызовом и конфигурацией. Ни наличие файла, ни mtime, ни успешные `history
verify` и `report show` не доказывают свежий успешный drill. Используйте
неизменяемый отчёт конкретной попытки из истории; если ожидаемой попытки нет,
проверяйте журнал планировщика.

## Установить service

В архив входит `examples/scheduling/pgdrill-cluster-a.service`:

```ini
[Unit]
Description=pgdrill recovery readiness check for cluster-a
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=pgdrill
Group=pgdrill
UMask=0077
WorkingDirectory=/var/lib/pgdrill
EnvironmentFile=/etc/pgdrill/cluster-a.env
ExecStart=/usr/local/bin/pgdrill run -f /etc/pgdrill/cluster-a.yaml -history-dir /var/lib/pgdrill/history
TimeoutStartSec=12h
TimeoutStopSec=30min
KillMode=mixed
KillSignal=SIGTERM
Restart=no
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/var/lib/pgdrill
```

Согласуйте пути конфигурации, отчёта, work и history с
[каталогами первого drill](../first-drill.md). Все настройки путей должны быть
абсолютными; `WorkingDirectory` дополнительно фиксирует базу для относительных
путей. Подготовьте `/etc/pgdrill/cluster-a.env`: владелец root, права `0600`,
файл должен существовать даже пустым. Это синтаксис environment-файла systemd,
не shell-скрипт: без `export`, подстановки команд и shell-профиля. Задайте
нужный `PATH` или явные пути бинарников, включая отдельные probes.
Окружение администратора не передаётся service автоматически.

Для credentials используйте согласованный механизм провайдера или этот
приватный environment-файл. Не помещайте их в unit и репозиторий.
`ProtectHome` скрывает домашние каталоги, `PrivateTmp` меняет пространство
временных файлов: разместите нужные credentials и постоянное состояние по
явным путям вместо отключения всех защит. Native validation может требовать
записи метаданных и блокировок в каталоге провайдера, а также отдельных записей
логов и кеша; см. [требования провайдеров](../providers.md). В примере
`ReadWritePaths` не разрешает запись вне `/var/lib/pgdrill`. Добавляйте только
отдельно согласованные пути и проверяйте их обычные права и владельцев:
systemd не выдаёт файловый доступ, которого нет у пользователя исполнения.

`TimeoutStartSec` ограничивает весь oneshot-вызов, не только старт PostgreSQL.
`RuntimeMaxSec` не заменяет его для oneshot. `TimeoutStopSec` задаёт отдельный
бюджет остановки и финализации. Примерные 12 часов и 30 минут нужно сверить с
включёнными операциями и поведением хранилища; это не гарантированные верхние
границы.
[Таймауты service в systemd](https://github.com/systemd/systemd/blob/v256/man/systemd.service.xml)

`KillMode=mixed` сначала отправляет сигнал pgdrill, чтобы engine мог отменить
дочерние команды и выполнить очистку принадлежащих ему ресурсов. Остальные
процессы могут быть принудительно завершены после выхода основного процесса
или истечения срока остановки. Это ограничение процессов, не доказательство
cleanup. После принудительной остановки нужны проверка и, при необходимости,
[восстановление состояния попытки](failures.md).
[Завершение процессов в systemd](https://github.com/systemd/systemd/blob/v256/man/systemd.kill.xml)

При первой установке выполните из каталога распакованного архива:

```sh
sudo install -o root -g root -m 0644 examples/scheduling/pgdrill-cluster-a.service /etc/systemd/system/pgdrill-cluster-a.service
sudo systemd-analyze verify /etc/systemd/system/pgdrill-cluster-a.service
sudo systemctl daemon-reload
sudo systemctl start --no-block pgdrill-cluster-a.service
systemctl show pgdrill-cluster-a.service -p ActiveState -p SubState -p Result -p ExecMainStatus -p InvocationID -p ExecMainStartTimestamp -p ExecMainExitTimestamp
sudo journalctl -u pgdrill-cluster-a.service --since today --no-pager
```

После завершения oneshot обычно возвращается в `inactive`; само по себе это
не ошибка. Дождитесь завершения, сопоставьте вызов с его отчётом и историей и
примите cleanup до включения расписания. Ни `Restart=always`, ни автоматический
повтор при ошибке не используются.

`start --no-block` подтверждает только принятие запроса на запуск systemd,
не успешное выполнение drill. `systemctl show` показывает текущее состояние,
а не долговременную запись о выполнении. После выгрузки неактивного unit поля
`InvocationID`, код завершения и временные отметки могут очиститься или
сброситься. Более поздний `Result=success` без идентичности выполнения не
доказывает завершённый drill. Сохраняйте журнал и сопоставляйте строки `ID` и
`Attempt` из итогового вывода с историей.
[Хранение состояния unit в systemd](https://github.com/systemd/systemd/blob/v252/man/systemd.unit.xml)

Для просмотра завершённого вызова найдите его `_SYSTEMD_INVOCATION_ID` в
подробном журнале, затем используйте именно это значение:

```sh
sudo journalctl -u pgdrill-cluster-a.service --since today --output=verbose --no-pager
sudo journalctl _SYSTEMD_INVOCATION_ID='<invocation-id>' --no-pager
```

Идентификатор вызова systemd не равен run ID или attempt ID pgdrill.
Отфильтрованный вывод содержит сообщения процессов; сохраняйте также журнал
unit с диагностикой запуска, таймаута и остановки от самого systemd. Если
нужные записи журнала уже удалены по сроку хранения, отмечайте невозможность
сопоставления, а не принимайте старый отчёт за результат этого вызова.

## Выбрать одно расписание

В архиве находится `examples/scheduling/pgdrill-cluster-a.timer`:

```ini
[Unit]
Description=Run pgdrill for cluster-a weekly

[Timer]
OnCalendar=Sun *-*-* 02:00:00 UTC
Persistent=true
RandomizedDelaySec=15m

[Install]
WantedBy=timers.target
```

`Persistent=true` может запустить пропущенную проверку после включения или
простоя. Он не воспроизводит каждое пропущенное задание. Если service уже
работает, срабатывание таймера не создаёт второй экземпляр и не ставит отдельный
drill в очередь за каждый пропуск. Не используйте `RemainAfterExit=true`.
[Поведение таймеров systemd](https://github.com/systemd/systemd/blob/v256/man/systemd.timer.xml)

После успешной проверки service:

```sh
sudo install -o root -g root -m 0644 examples/scheduling/pgdrill-cluster-a.timer /etc/systemd/system/pgdrill-cluster-a.timer
sudo systemd-analyze verify /etc/systemd/system/pgdrill-cluster-a.service /etc/systemd/system/pgdrill-cluster-a.timer
sudo systemctl daemon-reload
sudo systemctl enable --now pgdrill-cluster-a.timer
systemctl list-timers --all pgdrill-cluster-a.timer
```

Альтернатива для systemd-хоста с cron: установите
`examples/scheduling/pgdrill-cluster-a.cron` как
`/etc/cron.d/pgdrill-cluster-a`, с владельцем root и правами `0644`:

```text
# /etc/cron.d/pgdrill-cluster-a; choose cron OR the systemd timer.
# Requires the reviewed systemd service; cron only triggers it.
# Uses the cron host's timezone, not the timer's explicit UTC calendar.
SHELL=/bin/sh
PATH=/usr/bin:/bin
0 2 * * 0 root /usr/bin/systemctl start pgdrill-cluster-a.service
```

Cron только запрашивает запуск. Engine по-прежнему выполняется от `pgdrill`
в том же service с теми же таймаутами, окружением и журналом. Это системный
crontab с полем пользователя, а не строка для `crontab -e`. Время определяется
часовым поясом cron-хоста. Не включайте оба способа одновременно. На хостах без
systemd нужна отдельно проверенная интеграция с job runner, обеспечивающая
аналогичные права, окружение, сериализацию, отмену и сохранение вывода.

Для последующих ручных запусков используйте `systemctl start` того же service.
Разные unit-файлы, прямые вызовы CLI и разные хосты этим unit не
сериализуются. Отдельно согласуйте общие work/report-пути, порты, пропускную
способность хранилища и ресурсы восстановления. Сериализация в планировщике не
заменяет проверку владения ресурсами в engine.

## Наблюдение и пауза

Настройте оповещения о ненулевом результате процесса/service, отсутствии
ожидаемого вызова, устаревшем последнем успехе, статусах failed/aborted/unknown,
недоказанных обязательных политиках, незавершённых попытках, ошибках cleanup,
проверки history/artifacts и нехватке ресурсов. Сохраняйте журнал service:
`Restart=no` не обеспечивает мониторинг или уведомления.

Чтобы приостановить таймер, не прерывая текущий drill:

```sh
sudo systemctl disable --now pgdrill-cluster-a.timer
systemctl show pgdrill-cluster-a.service -p ActiveState -p SubState -p MainPID
```

Для cron удалите или закомментируйте согласованную запись. Отключение
расписания не останавливает активный service. Предпочтительно дождаться
завершения; если прерывание согласовано, остановите service и проверьте результат:

```sh
sudo systemctl stop pgdrill-cluster-a.service
sudo journalctl -u pgdrill-cluster-a.service --since today --no-pager
```

Не возобновляйте запуск после неподтверждённой остановки или forced kill, пока
не проверены процессы executor и состояние принадлежащей ему цели.

## Хранение доказательств

Удаление истории двухфазное:

```sh
pgdrill history prune -store /var/lib/pgdrill/history -before 2026-01-01T00:00:00Z -keep-latest 2 -format json
```

Замените дату согласованной границей хранения. `-keep-latest 2` защищает
попытки **внутри каждого run ID**, а не последние два задания расписания или
два запуска кластера. Если в каждом run одна попытка, настройка может защищать
все запуски. Изучите план; не снижайте защиту только ради появления кандидатов
на удаление.

Применяйте только рассмотренный план, тем же бинарником и к неизменившейся истории:

```sh
pgdrill history prune -store /var/lib/pgdrill/history -before 2026-01-01T00:00:00Z -keep-latest 2 -confirm 'sha256:<reviewed-plan-digest>'
```

Удаление audit-класса требует отдельного разрешения. Сборка мусора artifacts
также требует плана и полной канонической области history. Политика хранения
не разрешает удаление незавершённых checkpoints. См. [доказательства](../evidence.md).

## Обновление или удаление

1. Приостановите выбранное расписание, затем завершите или согласуйте активные
   попытки.
2. Проверьте и сохраните history, artifacts, checkpoints, конфигурацию и
   идентификатор установленной сборки.
3. При обновлении установите согласованную сборку, выполните doctor и чтение
   каталога, затем примите контролируемый drill до возобновления расписания.
4. При удалении уберите только согласованные timer/cron, service и бинарник.
   После удаления unit-файлов выполните `systemctl daemon-reload`.
5. Архивируйте доказательства согласно политике хранения. Удалите credentials
   и отзовите доступ к хранилищу через их владельца. Не удаляйте рекурсивно
   `/var/lib/pgdrill`, хранилище резервных копий или восстановленные данные
   как неявную часть удаления программы.

Не откатывайте постоянное состояние простой заменой бинарника. Следуйте
инструкции сборки по обновлению и совместимости исторического состояния.
