# License and support

## Which version do you have?

Check `pgdrill version` and the `LICENSE` bundled with the executable.
The historical **v0.3.0-alpha.32** package shipped under the
PolyForm Noncommercial License 1.0.0. Building a new checkout does not
change the terms of a previously downloaded binary.

## Apache-2.0 builds

The current source and builds from it use the Apache License 2.0.
You may check your own databases, run paid recovery drills for clients
or ship pgdrill with a commercial product. When redistributing, include
the license, mark changed files and preserve applicable notices.

Source through `1f394e034609f3da0d7d547f96ed89b803e2ad07` also used
Apache-2.0. Some later development builds carried the pgdrill Internal Use
License 1.0. See `LICENSING.md` for the history, `NOTICE` for attribution and
`THIRD_PARTY_NOTICES.md` for dependencies.

## What support covers

pgdrill is pre-1.0. Check the [compatibility matrix](compatibility.md)
for the specific provider, PostgreSQL version, platform and recovery target.
An observation on one combination carries no guarantee about another.
Permission to deploy does not include incident response, a maintenance
contract or a promise to meet your RTO or RPO.

## Reporting a problem

Contact [tanswis42@gmail.com](mailto:tanswis42@gmail.com). For security
issues, write privately with the subject `pgdrill security`.

1. Include the output of `pgdrill version` and the archive SHA-256 or image digest.
2. Specify the OS, architecture, backup tool, PostgreSQL version and recovery target.
3. Give the shortest reproduction, expected outcome, exit status and cleanup state.
4. Include only the relevant, redacted lines of the report.

Do not send credentials, backup or WAL contents, personal data, raw provider
configuration or a complete evidence directory.
