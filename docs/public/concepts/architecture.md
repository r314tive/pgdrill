# Архитектура

## Граница engine

Core работает с canonical model и не знает внутренний формат backup provider.
Provider adapters преобразуют native metadata и команды в ограниченные типы,
а restore targets управляют только ресурсами, принадлежащими текущей попытке.

```text
                         +----------------------+
                         |   CLI / future API   |
                         +----------+-----------+
                                    |
                         immutable DrillSpec
                                    |
             +----------------------+----------------------+
             |                      |                      |
      +------v------+        +------v------+        +------v------+
      |  Provider   |        |    Core     |        |   Evidence  |
      |  adapters   +------->+   engine    +------->+   reports   |
      +------+------+        +------+------+        +-------------+
             |                      |
      native backup CLI       owned restore target
             |                      |
      backup repository       PostgreSQL + probes
```

## Основные инварианты

1. Provider identity фиксируется до selection и должна совпадать во всех
   downstream объектах.
2. Выбранный backup обязан принадлежать прочитанному canonical catalog.
3. Recovery target нормализуется и валидируется до mutation target.
4. Restore plan содержит provider-specific steps, но core контролирует их
   lifecycle, timeout и evidence.
5. Probes выполняются только против восстановленного PostgreSQL.
6. Policy оценивается по сохраненным фактам, missing proof не превращается в
   success.
7. Cleanup касается только ресурсов с ownership текущей attempt identity.

## Control plane

Текущий engine не содержит hosted scheduler или fleet controller. В repo есть
daemon-free planner, который компилирует typed inventory в immutable run specs,
но он не получает credentials и не запускает adapters.

Внутренние сервисы executor могут привязать задание к приватной локальной
конфигурации по точным ревизиям inventory и хешу файла. Секреты остаются на
executor, а существующий engine по-прежнему сверяет конфигурацию с заданием.
Внутренняя сборка локальных хранилищ изолирует рабочий отчёт каждой попытки и
отделяет его от неизменяемой истории завершённых попыток. Перед выполнением
проверяется, что хранилища не пересекаются с локальным каталогом восстановления.
Рабочий отчёт не служит доказательством завершения после потери процесса.
Эта интеграция ещё не является готовым сервисом controller/executor: внешние
хранилища секретов, ротация credentials во время работы и target fencing
остаются нереализованными.

Будущий control plane должен управлять intent, расписанием и summaries, а
restore executors должны оставаться внутри customer boundary. Report schema,
attempt identity и event/checkpoint contracts являются фундаментом такого
разделения.

## Shell boundary

Shell допускается для packaging, scheduler glue и customer compatibility
wrappers. Решения о backup selection, ownership, timeout, cleanup и terminal
status принадлежат Go control plane, а не shell pipeline.

## Данные и секреты

Core сохраняет bounded и redacted command evidence. Однако report может
содержать cluster identifiers, object names, timestamps и probe output.
Поэтому report/history/artifacts остаются customer data и требуют private
storage, retention и access control.
