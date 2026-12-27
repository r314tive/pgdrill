# Public Documentation Publication

Operator documentation is exported as a standalone static artifact. Readers
do not need a checkout and the web server receives only the built pages,
regardless of source repository visibility.

## Published Surface

The public site has two equivalent editions:

- Russian at <https://pgcraft.tech/pgdrill/docs/>;
- English at <https://pgcraft.tech/pgdrill/docs/en/>.

`docs/public-docs-manifest.yaml` is the publication contract. It declares the
two locale roots, their shared routes and assets, the allowed theme overrides,
and the repository files used as fact sources for each route.

Only these inputs may affect the static artifact:

- `docs/public/` for Russian pages;
- `docs/public-en/` for English pages;
- `docs/public-overrides/` for the allowlisted language-selector templates;
- `mkdocs.public.yml` and `mkdocs.public.en.yml` for navigation and build
  configuration;
- the pinned packages in `docs/requirements-public-docs.lock`.

Repository tests require exact route and asset sets in both locale roots. They
also reject symlinks, oversized payloads, links escaping a locale root, local
workstation paths, raw IPv4 addresses, credential-like assignments, and
unfinished `TODO` or `TBD` markers. Cross-locale checks compare heading
hierarchy, code-fence sequence, and executable `sh`, `bash`, `yaml`, and `json`
examples. Selected CLI, compatibility, release, support, and licensing facts are
checked against their canonical repository sources.

These checks reduce accidental disclosure and translation drift; they are not
a substitute for reviewing the generated artifact. Nothing under internal
`docs/`, `demo/`, `compatibility/evidence/`, `.notes/`, source-code, Git, or
local toolchain directories is copied merely because a public page cites it as
a fact source.

## Authoring Contract

Every public documentation change must:

1. update the same route in `docs/public/` and `docs/public-en/`;
2. preserve command, configuration, and report semantics across languages;
3. keep executable examples byte-equivalent;
4. update the route's fact sources when its factual basis changes;
5. avoid claiming version support beyond retained field evidence;
6. distinguish current engine behavior from roadmap or compatibility utilities;
7. update `CHANGELOG.md` when the change is user-visible.

Candidate versioning is not publication. Concrete download links must use a
version in the manifest's `download_versions` allowlist, added only after the
release publication checks pass. A guide describing development source must
say so rather than implying that an older published archive has those commands.
Installation examples must stop on missing inputs, checksum failure, or build
identity mismatch before the reader proceeds to installation or a drill.

Russian is the default URL, not a less complete edition. English is not a
summary. A concept that cannot be stated accurately in both editions is not
ready to publish.

## Build And Validation

Create the repository-local environment once, or again after the pinned
dependency lock changes:

```sh
make public-docs-setup
```

Run the complete documentation gate:

```sh
make public-docs-check
```

The command validates repository Markdown, compatibility summaries, the
private/public boundary, locale parity, and local links. It then builds the
Russian site into `dist/public-docs/` and the English site into
`dist/public-docs/en/`, treating MkDocs warnings as errors. The generated
directory is disposable, ignored by Git, and must be rebuilt from the exact
candidate commit.

The `public-docs` CI job installs the pinned toolchain and repeats this gate on
branch pushes and pull requests. It has no deployment credentials and does not
publish the result.

## Local Review

After a successful build, serve the combined artifact:

```sh
make public-docs-serve
```

Review at least:

- both home pages and one deep link in each locale;
- exact-page language switching in both directions;
- desktop and narrow mobile navigation;
- search in Russian and English;
- wide compatibility tables and long command examples;
- pre-1.0 wording, release links, license, and support boundaries;
- browser console errors and page-level horizontal overflow.

Stop the local server before finishing the review.

## Deployment Model

The current host serves release directories owned by a locked, no-login
`pgdrill-docs` system account. A root-owned `current` symlink selects one
immutable static release. The existing `pgcraft.tech` Caddy configuration
exposes only that selected directory under `/pgdrill/docs/`; the English build
is the nested `/en/` directory in the same release.

Publication must:

1. start from a clean, reviewed, immutable commit;
2. run `make public-docs-check` for that commit;
3. inspect `dist/public-docs/` for unexpected files before transfer;
4. copy only that directory into a new server-side release directory;
5. make directories readable and searchable, and files read-only, by the web
   server without granting it source-repository access;
6. switch `current` atomically only after the complete copy succeeds;
7. verify both locale roots, representative deep links, the language selector,
   CSS, search assets, and HTTP status over HTTPS;
8. retain the previously selected release until rollback is no longer needed.

Never transfer `.git`, source code, raw MkDocs sources, repository
configuration, compatibility evidence, credentials, local caches, or the
Python virtual environment.

## Rollback

Rollback selects the previous immutable release with the same atomic `current`
symlink operation. Verify Russian and English URLs after the switch. Do not
edit generated HTML in place: fix the source, rebuild, and publish a new
release so that Git and the deployed artifact remain auditable.
