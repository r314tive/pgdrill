# Совместимость

## Как читать таблицу

Запись в таблице означает exact retained field observation, а не непрерывный
диапазон и не cross-product всех значений строки. Например, наличие PostgreSQL
17 и 18 не доказывает каждую промежуточную комбинацию provider, architecture,
storage и recovery target.

Таблица ниже проверяется автоматически по exact `field` entries из
`compatibility/matrix.yaml`. Колонка Field points показывает количество
отдельных observations, а не число допустимых cross-product combinations.

<!-- public-compatibility-summary:start -->
| Адаптер или target | Точные версии implementation | Точные версии PostgreSQL | Платформы | Recovery targets | Field points | Последнее наблюдение |
| --- | --- | --- | --- | --- | ---: | --- |
| WAL-G provider | `3.0.7`, `3.0.8` | `14.23`, `15.18`, `16.14`, `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 32 | 2026-08-12 |
| Barman provider | `3.13.3`, `3.19.1` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| pgBackRest provider | `2.55.1`, `2.58.0`, `2.59.0` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 17 | 2026-08-12 |
| pg_probackup provider | `2.5.15`, `2.5.16` | `17.10`, `18.3`, `18.4` | `linux/amd64`, `linux/arm64` | `latest`, `timestamp` | 15 | 2026-08-12 |
| CloudNativePG target | `1.26.0`, `1.26.3`, `1.29.2` | `15.13`, `15.17` | `linux/amd64`, `linux/arm64` | `latest` | 3 | 2026-07-28 |
<!-- public-compatibility-summary:end -->

Эта таблица является обзором. Для конкретной комбинации нужно читать исходную
matrix entry и ее limitations. Contract поставки дополнительно определяется
version, commit, MANIFEST/SBOM, release evidence и согласованным evaluation
scope.

WAL-G 3.0.7 присутствует только как историческое observation со scope
`current_cluster`. Этот scope проверяет source cluster и repository, но не
выбранный backup. Текущий passed canonical report требует selected-backup
validation, поэтому positive release campaign начинается с WAL-G 3.0.8.

## Уровни evidence

| Уровень | Что доказано |
| --- | --- |
| Fixture | Parser/mapper обработал сохраненный representative output. |
| Controlled integration | Реальный tool прошел disposable test topology. |
| Field observation | Exact version/topology drill сохранен как reviewed evidence. |
| Customer pilot | Exact customer boundary проверен с согласованным claim. |
| Supported | Есть опубликованный artifact, support policy и договорная граница. |

Высокий уровень не переносится автоматически на соседнюю version.

## Paths вне field table

Некоторые parser-only или read-only compatibility utilities существуют для
исследования старых protocols, но не являются recovery workflow. В частности,
профиль `legacy_2_4_recovery_only` не строит restore plan и отклоняет
`pgdrill run`. Такой path не создает recoverability claim и не расширяет
таблицу выше.

## Protocol range и support range

Doctor может допускать version range, если command protocol известен. Это
технический admission gate, а не обещание field compatibility каждой версии в
range.

## Новая версия

Для расширения matrix нужны:

1. exact provider/PostgreSQL/platform identity;
2. immutable pgdrill candidate;
3. native catalog и validation;
4. physical latest/PITR restore по заявленному scope;
5. probes, policy и cleanup;
6. retained sanitized evidence;
7. review того, что observation не расширяет claim больше доказанного.
