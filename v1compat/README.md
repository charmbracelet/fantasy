# v1compat

Runs a fantasy v2 `Model` behind the fantasy v1 `LanguageModel` interface, so a
v1 program (Crush) can move its providers to v2 without touching its agent
code. See the package documentation for what is and is not bridged.

```go
lm := v1compat.LanguageModel(messages.New(key),
    v1compat.WithModel("claude-sonnet-4-5"),
    v1compat.WithProvider("anthropic"))
```

## This module cannot be fetched yet

`go.mod` has

```
replace charm.land/fantasy/v2 => ../
```

and requires `charm.land/fantasy/v2 v2.0.0-00010101000000-000000000000`, a
placeholder. A `replace` is read only in the main module, so **a consumer's
`go get charm.land/fantasy/v1compat` fails** until `charm.land/fantasy/v2`
has a real tag the requirement can name. Inside this repository the module
builds and tests as is (`cd v1compat && go test ./...`).

## Releasing

v1compat is a nested module of the repository whose root module is
`charm.land/fantasy/v2`, so its tags carry the directory as a prefix:

```
v1compat/v0.1.0
```

(`v1compat/vX.Y.Z`; the module path is `charm.land/fantasy/v1compat`, its
directory from the repository root, without the root module's `/v2`
suffix.) The steps, once v2 is tagged:

1. Tag `charm.land/fantasy/v2` (`vX.Y.Z`) first.
2. In `v1compat/go.mod`, require that tag instead of the placeholder and
   delete the `replace`.
3. Keep local development working with a `go.work` at the repository root
   (`go work init . ./v1compat`): it carries the local replacement the
   `go.mod` no longer has.
4. Tag `v1compat/vX.Y.Z`.

## Response Extra

`WithMetadata` passes `ResponseInfo.Extra` through, but v1 requests cannot
ask for it: a bridge user sees it only if they construct the v2 model with
`CaptureExtra` set on its Options.

## Cost

It requires `charm.land/fantasy` v0.48.5 (fantasy v1) and imports v1's
anthropic, google and openai provider packages for the reasoning metadata
types Crush asserts on. A minimal Messages-client program is 5.97 MB stripped
without v1compat and 32.4 MB with it, nearly all of it those providers' SDKs;
a program that already links them (Crush does) pays only the bridge itself.
A v2 program that does not import v1compat links none of it, which
`TestCoreIsV1Free` checks with `go list -deps`.

## Tests

The bridge tests replay recorded cassettes through a small private helper
in `cassette_test.go`: this module's path is outside `charm.land/fantasy/v2`,
so Go's internal rule keeps it away from v2's `internal/cassette`.
