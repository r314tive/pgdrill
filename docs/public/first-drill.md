# Первый recovery drill

Для знакомства с инструментом без существующего хранилища сначала можно
пройти [локальное демо из архива](local-demo.md) на синтетических данных.
Инструкция ниже относится к отдельно согласованной проверке вашего бэкапа.

## 1. Зафиксируйте recovery claim

До запуска ответьте письменно:

- какой cluster и backup provider проверяются;
- как выбирается backup;
- до какой точки требуется восстановление;
- какие проверки данных обязательны;
- какие RTO/RPO и backup-age limits применяются;
- где расположен disposable target;
- кто подтверждает cleanup и принимает результат.

Если эти ответы не определены, отчет будет техническим экспериментом, а не
доказательством согласованной recovery readiness.

## 2. Подготовьте каталоги

Эти команды для Linux предполагают, что непривилегированный пользователь
`pgdrill` и одноимённая группа уже существуют. Проверьте это через
`id pgdrill`; если их нет, создайте штатными средствами подготовки сервера.
Архив с бинарником не создаёт пользователей. Не подменяйте эту учётную запись
пользователем исходного PostgreSQL только ради упрощения установки.

```sh
sudo install -d -o root -g pgdrill -m 0750 /etc/pgdrill
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/work/cluster-a
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/reports/cluster-a
sudo install -d -o pgdrill -g pgdrill -m 0700 /var/lib/pgdrill/history
```

`work_dir` не должен быть source `PGDATA`, backup repository, shared
application path или корнем filesystem.

## 3. Создайте config

```sh
install -d -m 0700 "$HOME/.config/pgdrill"
pgdrill sample-config -provider wal-g \
  -output "$HOME/.config/pgdrill/cluster-a.yaml"
```

Выберите `wal-g`, `barman`, `pgbackrest` или `pg_probackup`. Команда создаёт
только приватный файл конфигурации и отказывает, если путь уже существует.
Для старой сборки сначала проверьте `sample-config -h`. Настройки проверок
каждого шаблона описаны в [конфигурации](configuration.md).

Отредактируйте файл до установки. Замените настройки хранилища и укажите
следующие два пути, соответствующие каталогам из шага 2:

```yaml
target:
  work_dir: /var/lib/pgdrill/work/cluster-a
report:
  path: /var/lib/pgdrill/reports/cluster-a/current.json
```

Это поля для изменения в полном файле, не отдельная конфигурация.
Также проверьте роль и базу в восстановленном PostgreSQL, пути к исполняемым
файлам, таймауты, проверки и лимиты восстановления. SQL из примера является
только smoke-проверкой. Передавайте credentials через окружение или механизм
секретов провайдера. Затем установите проверенную конфигурацию:

```sh
sudo install -o root -g pgdrill -m 0640 \
  "$HOME/.config/pgdrill/cluster-a.yaml" /etc/pgdrill/cluster-a.yaml
```

Остальные команды выполняйте от пользователя `pgdrill`, с тем же окружением
провайдера и доверенными путями к инструментам, которые будут использоваться
при запусках по расписанию.
Для интерактивной сессии в Linux администратор с нужными правами может выполнить
`sudo -u pgdrill -H /bin/bash`. Задайте проверенное окружение в этой оболочке:
не рассчитывайте, что `sudo` сохранил credentials или `PATH` вызывающего пользователя.
Рабочий каталог при этом тоже не меняется. В оболочке пользователя `pgdrill`:

```sh
umask 077
cd /var/lib/pgdrill
```

Используйте абсолютные пути в конфигурации. Диагностический вывод ниже
сохраняется в подготовленный приватный каталог отчётов, а не в текущий каталог
администратора.

## 4. Выполните read-only preflight

```sh
pgdrill doctor -f /etc/pgdrill/cluster-a.yaml
```

`doctor` проверяет config, исполняемые файлы и допустимые version protocols. Он
не читает backup catalog, не создает target и не запускает restore.

Остановитесь при первом fail. Не обходите version gate wrapper-скриптом или
переименованным binary.

## 5. Прочитайте catalog

```sh
pgdrill catalog list \
  -f /etc/pgdrill/cluster-a.yaml \
  -format json \
  >/var/lib/pgdrill/reports/cluster-a/catalog.json
```

Проверьте provider identity, backup IDs, status, timestamps и selection
boundary. Catalog discovery остается read-only, но обращается к реальному
repository через provider CLI.
При ошибке команды остановитесь. Перенаправление в оболочке может создать
пустой файл ещё до запуска команды; наличие файла не доказывает корректность
каталога резервных копий.

## 6. Проверьте target и capacity

- свободного места должно хватать на restored data, WAL replay и temporary
  provider files;
- report/history должны находиться вне disposable work directory;
- port и process identity не должны конфликтовать с live PostgreSQL;
- cleanup должен владеть только target текущей попытки.

## 7. Запустите drill

```sh
run_id="cluster-a-$(date -u +%Y%m%d)"
attempt_id="${run_id}-$(date -u +%H%M%S)"
printf 'run-id=%s attempt-id=%s\n' "$run_id" "$attempt_id"

pgdrill run \
  -f /etc/pgdrill/cluster-a.yaml \
  -run-id "$run_id" \
  -attempt-id "$attempt_id" \
  -history-dir /var/lib/pgdrill/history
```

Команда выполняет физический restore и создает target. Не запускайте вторую
попытку на тех же work/report paths.

### Наблюдение из другой сессии

`run` выводит сводку после завершения. Пока он работает, откройте другую
сессию под той же учётной записью исполнения и укажите напечатанные выше ID:

```sh
pgdrill history show -store /var/lib/pgdrill/history \
  -attempt-id '<attempt-id>' '<run-id>'
```

Команда читает сохранённые события этапов, но не проверяет, работает ли
исполнитель сейчас. Во время долгой команды провайдера новое событие этапа
может появиться только после её завершения. Счётчика байтов, прогноза времени
и heartbeat в этом представлении нет. Повторите команду, чтобы прочитать новые
события. Отсутствие итогового отчёта, даже после события `run_finished`, не
подтверждает восстановление или очистку. Не используйте старый `current.json`
как индикатор прогресса этой попытки.

Чтобы прервать запуск в терминале, нажмите Ctrl-C один раз и дождитесь
завершения отмены и очистки. Повторный сигнал или принудительное завершение
процесса могут прервать финализацию. Для запуска через systemd используйте
порядок остановки из раздела [Расписание](operations/scheduling.md).

## 8. Примите или отклоните результат

```sh
pgdrill history show -store /var/lib/pgdrill/history -attempt-id "$attempt_id" "$run_id"
pgdrill report show /var/lib/pgdrill/reports/cluster-a/current.json
pgdrill history verify -store /var/lib/pgdrill/history
```

Переменные относятся к запуску выше. В новой оболочке возьмите точные ID из
его сводки. При ранней ошибке прежний `current.json` может остаться неизменным,
а новая запись в истории не появится. Успешное чтение отчёта или проверка
хранилища сами по себе не означают успешный drill; не принимайте отчёт другой
попытки за результат этого запуска.

Принимайте claim только если одновременно:

- terminal status равен `passed`;
- выбран правильный backup и recovery target;
- provider validation имеет ожидаемый terminal status;
- все required probes прошли;
- required policy verdicts равны `passed`;
- cleanup завершен и, для delete policy этого примера, отсутствие owned target
  доказано;
- report соответствует тому же run/attempt/config.

`unknown`, отсутствующий report или skipped required check не являются pass.

## 9. Повторите вручную

До включения scheduler выполните два последовательных successful drills с
разными attempt IDs и независимо проверьте cleanup. Один успешный запуск не
показывает устойчивость процесса.
