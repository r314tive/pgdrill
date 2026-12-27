# Verify a WAL-G archive at a fixed address

A repository address, a backup name and a PostgreSQL system identifier can all
stay the same when someone replaces an object. For a native local drill,
pgdrill can compare a read-only FILE snapshot with a digest retained by an
independent operator. A passing drill then covers both the configured route
and the stored contents of that snapshot.

## Establish a reference

Use an offline, complete archive or a consistent filesystem snapshot. Include
the base backup, any incremental ancestors, WAL, timeline history and metadata.
Keep the reference outside the tree, in a trusted inventory with the source
and capture time. For example, on the trusted source side run

```sh
pgdrill archive digest -source /srv/frozen/main
```

Record the complete `sha256:` value. Computing it for the first time on an
already replaced archive cannot detect the earlier substitution. Every added
WAL segment changes this reference. Use a new snapshot for a growing archive.

## Prepare a private copy

Skip copying if you already have an isolated snapshot. Otherwise, with the
trusted digest in `PIN`, an existing private parent and a new destination,
run the following example with a 10 GiB regular-file payload limit.

```sh
pgdrill archive snapshot -source /srv/frozen/main -destination /srv/drills/main \
  -digest "$PIN" -max-bytes 10737418240
```

The copy preserves file modification times, checks its input while copying
and rereads the destination. Budget extra space for metadata and PostgreSQL.
Keep the destination outside the source and restore work directory. A crash
can leave a partial copy. Use a fresh destination for a retry. Target cleanup
has no authority to remove this snapshot.

Mount the snapshot read-only at `/archive` in the Linux executor, including
any nested mounts. Prevent other writers through the host or alternate mounts.
Keep parent directories, mount namespace and backing storage stable until
PostgreSQL stops. File permissions alone are insufficient. The archive must
be readable by the executor without symlinks or special files.

## Run and verify

In the existing drill config, set `provider.archive_content_digest` to the
literal recorded value and `provider.env.WALG_FILE_PREFIX` to `/archive`.
Unset `WALG_PREFETCH_DIR`. The bound profile sets
`WALG_DOWNLOAD_CONCURRENCY=1` and rejects conflicting values. Use a fresh
private target with a local `pg_wal` and no pre-existing WAL-G prefetch cache.

```sh
pgdrill run -f drill.yaml
pgdrill report archive -report-digest "$REPORT_DIGEST" -digest "$PIN" report.json
```

Set `REPORT_DIGEST` from the independently retained terminal decision for
this attempt. See [report identity](report-format.md#offline-proof-identity).
The source reference and terminal digest are both required.

The first full scan runs before backup discovery. The second runs after
backup fetch, before PostgreSQL starts. Both count towards elapsed drill time.
Allow for two full archive reads in addition to the restore itself.

The second command reads the report offline. It returns zero and prints the
digest only for a passed current report with matching spec, discovery and
launch observations. It uses the independent value supplied on the command
line. A failed report, historical report or route-only drill cannot satisfy
this check. Keep the report and its original decision digest trustworthy.

## Scope and format

Direct S3, GS, Azure and Swift drills establish routing only. The content
option rejects these routes and managed targets. For a cloud export, this
workflow proves the contents of the materialized FILE tree. The operator
must establish the relationship to the original object versions separately.

The SHA-256 input begins with ASCII `pgdrill.archive-tree/v1` and a zero
byte. Visit regular files in Go `fs.WalkDir` order, recursively sorting each
directory by name. Append the byte length of each UTF-8 relative path, the
slash-separated path, file size, Unix modification seconds, nanosecond
fraction and the file bytes. All numbers occupy eight bytes in big-endian
order, with negative seconds represented in two's complement. WAL-G can
use sentinel modification times in its catalog. Filesystem precision
loss therefore fails verification. Ownership, modes and empty directories
are excluded. An archive without regular files is invalid.

The proof assumes trusted executables and an immutable snapshot across
both scans and recovery. A read-only mount cannot prevent an external
writer from changing the backing data between observations. This check
does not authenticate the original producer, trace every WAL read, certify
the restored database or measure [source freshness](source-marker.md).
