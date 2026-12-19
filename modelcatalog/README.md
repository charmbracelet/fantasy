# modelcatalog

Maps a Charm Catwalk catalog onto fantasy v2's neutral request settings, so a
catalog consumer stops carrying per-provider switches and model-name
heuristics for reasoning and compression.

```go
for _, p := range embedded.GetAll() { // or catwalk.New().GetProviders(...)
	// One transport per provider: the encoding is the provider's.
	t := &transport.Client{BaseURL: p.APIEndpoint}
	if err := modelcatalog.SetCompress(p, t, map[string]transport.Compressor{
		"brotli": brotliCompressor, // yours: charm.land/fantasy/v2/transport/brotli
	}); err != nil {
		return err // a declared encoding with no compressor is reported, not ignored
	}
	for _, m := range p.Models {
		req := &fantasy.Request{Model: m.ID}
		if cfg, ok := modelcatalog.Reasoning(m); ok {
			req.Reasoning = &cfg // the model's default level
			// want is the user's choice, clamped to what the model takes.
			// ok false means it was refused or cannot be named, and the
			// model's default stands.
			if level, ok := modelcatalog.Effort(m, want); ok {
				req.Reasoning.Effort = level
			}
		}
		_ = req
	}
}
```

- `Effort` clamps a chosen level to the model's advertised `effort_levels`.
  `ok` false means "do not set the field": the model cannot reason, the ask
  was refused (no "off" on a model that cannot turn thinking off), or the
  catalog lists a level this version cannot name.
- `DefaultEffort` is the model's `default_effort_level`, else its first level.
- `Reasoning` builds a `fantasy.ReasoningConfig` from `thinking`; `ok` false
  for never, unset, and for a thinking mode this version does not know.
- A model marked always-thinking that still lists `effort_levels` is clamped
  like any other, and `Reasoning` reports true for it with the model's own
  default, so the clamp is reached. Only always-thinking models with no
  levels report false: there is nothing there to choose.
- `Encoding` reports a provider's declared request encoding; `SetCompress`
  installs gzip from the core, or the caller's compressor for anything else.

Reading a catalog pulls in `charm.land/catwalk/v3` and its
`github.com/charmbracelet/x/etag` requirement. It is a separate module so a
v2 program that never reads a catalog links neither, and brotli stays the
caller's dependency (this module never imports `transport/brotli`).

## This module cannot be fetched yet

`go.mod` has

```
replace charm.land/fantasy/v2 => ../
```

and requires `charm.land/fantasy/v2 v2.0.0-00010101000000-000000000000`, a
placeholder. A `replace` is read only in the main module, so **a consumer's
`go get charm.land/fantasy/v2/modelcatalog` fails** until
`charm.land/fantasy/v2` has a real tag the requirement can name. At release
the replace becomes that tag. Inside this repository the module builds and
tests as is (`cd modelcatalog && go test ./...`).

## Releasing

modelcatalog is a nested module of the repository whose root module is
`charm.land/fantasy/v2`, so its tags carry the directory as a prefix:

```
modelcatalog/v0.1.0
```

(`modelcatalog/vX.Y.Z`; the module path is
`charm.land/fantasy/v2/modelcatalog`.) The steps, once v2 is tagged:

1. Tag `charm.land/fantasy/v2` (`vX.Y.Z`) first.
2. In `modelcatalog/go.mod`, require that tag instead of the placeholder and
   delete the `replace`, then run `go mod tidy` so `go.sum` gains the
   `charm.land/fantasy/v2` lines; without them this module's tests fail from
   the module cache.
3. Keep local development working with a `go.work` at the repository root
   (`go work init . ./v1compat ./modelcatalog`): it carries the local
   replacement the `go.mod` no longer has.
4. Tag `modelcatalog/vX.Y.Z`.