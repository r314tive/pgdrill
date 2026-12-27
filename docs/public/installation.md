# Установка

## Сборка из исходников

Вам понадобятся Git, Make и версия Go из файла `.go-version`.

```sh
git clone https://github.com/r314tive/pgdrill.git
cd pgdrill
make build
./bin/pgdrill version
```

## go install

```sh
go install github.com/r314tive/pgdrill/cmd/pgdrill@v0.3.0-alpha.34
```

CLI покажет версию модуля. Чтобы получить сборку с хешем коммита и датой, скачайте подписанный архив.

## Готовая сборка

Если вы используете архив из GitHub Releases, сверьте его с тегом
и коммитом выпуска. Для проверки понадобятся

- архив для узла, на котором будут выполняться проверки;
- общий файл контрольных сумм SHA-256;
- точную версию и полный хеш коммита исходного кода через доверенный канал;
- соответствующую документацию и границы совместимости;
- файлы подписей и SBOM, если сборка передается как подписанный релиз.

У неопубликованной локальной сборки могут быть контрольные суммы без подписей
процесса выпуска релиза. Это не равнозначно подписанному релизу или поддержке
промышленной эксплуатации.
Не заменяйте запрошенную сборку старым публичным архивом только потому, что его
ссылка работает. До принятия сборки изучите [условия поддержки](reference/support.md) и
[совместимость](reference/compatibility.md).

## Выберите платформу

Выполняйте проверку на узле, где будет запускаться pgdrill. Задайте переменные окружения по
согласованным данным поставки, а не по выводу непроверенного бинарника:

| Переменная | Значение |
| --- | --- |
| `PGDRILL_VERSION` | Версия из тега без начального `v`. |
| `PGDRILL_COMMIT` | Полный SHA коммита выпуска. |
| `PGDRILL_PLATFORM` | Один из суффиксов платформ ниже. |

| Узел выполнения | Суффикс платформы |
| --- | --- |
| Linux x86-64 | `linux_amd64` |
| Linux ARM64 | `linux_arm64` |
| macOS Intel | `darwin_amd64` |
| macOS Apple Silicon | `darwin_arm64` |

Задайте все три значения командой `export`, чтобы они были доступны командам ниже.
Поместите полученные архив и файл контрольных сумм в рабочий каталог,
доступный только вашей учетной записи. Их имена:
`pgdrill_${PGDRILL_VERSION}_${PGDRILL_PLATFORM}.tar.gz` и
`pgdrill_${PGDRILL_VERSION}_checksums.txt`.

Архив содержит статический бинарник, эксплуатационную документацию, лицензию
проекта, описание перехода между лицензиями и уведомления о сторонних компонентах.
CLI систем резервного копирования и утилиты PostgreSQL в него не входят.
SBOM конкретной версии, если он передан, перечисляет зависимости сборки;
условия их использования находятся в
`THIRD_PARTY_NOTICES.md` внутри архива.

## Требования к узлу выполнения

- CLI системы резервного копирования и утилиты PostgreSQL, необходимые выбранной конфигурации;
- доступ на чтение к хранилищу резервных копий;
- согласованные права записи метаданных и блокировок, если их требуют native-операции провайдера; см. [deployment](operations/deployment.md);
- отдельная цель восстановления с правами записи и достаточным свободным местом;
- закрытые каталоги для отчетов, истории запусков и артефактов;
- сетевой доступ только к необходимым адресам систем резервного копирования, PostgreSQL или Kubernetes.

Для проверки в условиях, близких к промышленной эксплуатации, выделите отдельный
рабочий узел. Не запускайте ее на сервере исходной базы ради удобства.
Командам проверки нужны оболочка POSIX, `awk`, `tar` и
`sha256sum` либо `shasum`.

## Проверьте полученный архив

Файл контрольных сумм должен быть получен через доверенный канал либо пройти
проверку подписи по процедуре ниже до запуска бинарника. Контрольная сумма,
скачанная вместе с архивом, сама по себе не доказывает его происхождение.

Выполняйте команду из каталога с архивом и файлом контрольных сумм. Она
останавливается при первой ошибке, не устанавливает бинарник и не запускает
проверку восстановления. Если каталог распаковки уже существует, выполнение
прервется: его содержимое не будет перезаписано.

```sh
sh -eu <<'SH'
version="${PGDRILL_VERSION:?Set the agreed archive version without v}"
commit="${PGDRILL_COMMIT:?Set the agreed full source commit}"
platform="${PGDRILL_PLATFORM:?Set the execution-host platform}"
case "$version" in ''|v*|*[!0-9A-Za-z.+-]*) exit 2 ;; esac
case "$commit" in *[!0-9a-f]*) exit 2 ;; esac
case "${#commit}" in 40|64) ;; *) exit 2 ;; esac
case "$platform" in
  linux_amd64|linux_arm64|darwin_amd64|darwin_arm64) ;;
  *) exit 2 ;;
esac
archive="pgdrill_${version}_${platform}.tar.gz"
checksums="pgdrill_${version}_checksums.txt"
directory="pgdrill_${version}_${platform}"
test ! -e "$directory"
test ! -L "$directory"
expected="$(awk -v name="$archive" '$2 == name {print $1}' "$checksums")"
test "${#expected}" -eq 64
case "$expected" in *[!0-9a-f]*) exit 1 ;; esac
if command -v sha256sum >/dev/null 2>&1; then
  printf '%s  %s\n' "$expected" "$archive" | sha256sum --check -
else
  printf '%s  %s\n' "$expected" "$archive" | shasum -a 256 --check -
fi
tar -xzf "$archive"
identity="$("./$directory/pgdrill" version)"
case "$identity" in
  "pgdrill v$version ($commit,"*")") printf '%s\n' "$identity" ;;
  *) printf '%s\n' 'Unexpected build identity; do not install' >&2; exit 1 ;;
esac
SH
```

При ошибке не продолжайте. Несовпадение требует исправленной поставки, а не
редактирования контрольных сумм или подмены ожидаемых версии и коммита данными
из неожиданного бинарника. Проверяется выбранная сборка, а не ее совместимость
с хранилищем резервных копий.

## Проверка подписи

Задайте `PGDRILL_RELEASE_REPOSITORY` по проверенным сведениям о выпуске.
Для [v0.3.0-alpha.33](https://github.com/r314tive/pgdrill/releases/tag/v0.3.0-alpha.33)
укажите `r314tive/pgdrill-public` и коммит
`b711302c813391d496dc84de3c258240ebaed1e3`. Подпись сохраняет имя
репозитория на момент выпуска. Для новых выпусков после переименования
и архивной alpha.32 подписант — `r314tive/pgdrill`.

Для релиза, подписанного процессом выпуска в GitHub Actions, получите файл подписи
`pgdrill_${PGDRILL_VERSION}_checksums.sigstore.json` вместе с контрольными суммами.
Используйте Cosign `3.1.3` или новее; фильтры удостоверения подписанта и workflow описаны в
[справочнике verify-blob](https://github.com/sigstore/cosign/blob/v3.1.3/doc/cosign_verify-blob.md).
Проверяйте и точный тег, и коммит:

```sh
sh -eu <<'SH'
version="${PGDRILL_VERSION:?Set the agreed archive version without v}"
commit="${PGDRILL_COMMIT:?Set the agreed full source commit}"
checksums="pgdrill_${version}_checksums.txt"
bundle="pgdrill_${version}_checksums.sigstore.json"
repository="${PGDRILL_RELEASE_REPOSITORY:?Set the approved owner/repo}"
case "$repository" in
  r314tive/pgdrill|r314tive/pgdrill-public) ;;
  *) printf '%s\n' 'Unexpected release repository' >&2; exit 1 ;;
esac
identity="https://github.com/$repository/.github/workflows/release.yml@refs/tags/v${version}"
cosign verify-blob \
  --new-bundle-format=true \
  --bundle "$bundle" \
  --certificate-identity "$identity" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository "$repository" \
  --certificate-github-workflow-ref "refs/tags/v${version}" \
  --certificate-github-workflow-sha "$commit" \
  --certificate-github-workflow-trigger push \
  "$checksums"
SH
```

Не подставляйте вымышленный тег релиза для проверки локальной сборки.
Отсутствие релизных подписей должно быть явно отражено в условиях оценки;
переименование файла их не заменяет.

## Установка без root

Только после успешной проверки перейдите в распакованный каталог и установите
бинарник в личный каталог:

```sh
sh -eu <<'SH'
cd "pgdrill_${PGDRILL_VERSION}_${PGDRILL_PLATFORM}"
install -d -m 0700 "$HOME/opt/pgdrill"
install -m 0755 ./pgdrill "$HOME/opt/pgdrill/pgdrill"
"$HOME/opt/pgdrill/pgdrill" version
SH
```

Используйте этот абсолютный путь либо добавьте `$HOME/opt/pgdrill` в `PATH` вашей оболочки.

## Системная установка на Linux

Другой вариант: из проверенного распакованного каталога используйте root
только для размещения файла:

```sh
sh -eu <<'SH'
sudo install -o root -g root -m 0755 ./pgdrill /usr/local/bin/pgdrill
sudo /usr/local/bin/pgdrill version
SH
```

Не запускайте проверку восстановления от root. Используйте выделенную учетную
запись и права из [руководства по развертыванию](operations/deployment.md), затем
перейдите к [первой проверке восстановления](first-drill.md).

## Обновление

1. Остановите запуск новых заданий и дождитесь завершения активной попытки.
2. Проверьте хранилища истории и артефактов.
3. Сохраните прежний бинарник, файл контрольных сумм и конфигурацию.
4. Проверьте новый архив, точную версию и коммит.
5. Выполните `doctor`, получите список резервных копий и проведите контролируемую проверку восстановления.
6. Возобновите расписание только после проверки отчета и результата очистки.

Для версий до 1.0 не выполняйте миграцию состояния поверх единственной копии
истории. Сначала мигрируйте копию в отдельный каталог и проверьте результат.
