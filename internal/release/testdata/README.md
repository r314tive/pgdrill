# BuildKit Provenance Fixtures

`buildkit-provenance-v0.2.json` retains the historical alpha.29 shape with an
empty builder identity and incomplete release arguments. It must not establish
current release identity.

`buildkit-provenance-v1.json` is reduced from a real two-platform OCI build on
2026-09-09 using BuildKit v0.32.2 at image index
`sha256:28a898719c18a33f4e8000685287fa36fd0dd9560c6440227d3a732d79bb41d8`.
It retains the amd64 statement's subject, effective request, dependencies and
builder identity. Optional internal build graph, invocation metadata and root
request metadata were omitted; the retained values are unchanged. The original
statement SHA256 is
`f31754fd02718e9268a9281abfb590cc54e4fa86919a55b4b817cbd5f80caf01`.

The previous verifier rejected that OCI layout with "SLSA provenance has no
build arguments". BuildKit v1 places effective arguments in
`buildDefinition.externalParameters.request.args`; v0.2 uses
`invocation.parameters.args`. See the pinned upstream
[format documentation](https://github.com/moby/buildkit/blob/v0.32.2/docs/attestations/slsa-provenance.md).
The tests keep exact release-argument and base-image verification and reject
ambiguous argument locations rather than choosing whichever one matches.
