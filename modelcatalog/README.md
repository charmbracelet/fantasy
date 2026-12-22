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
  was refused (no "off" on a model that always thinks), or the catalog
  lists a level this version cannot name. A toggleable model can always be
  turned off, and no other ask is ever clamped down to "none".
- `DefaultEffort` is the model's `default_effort_level`, else its first level.
- `Reasoning` builds a `fantasy.ReasoningConfig` from `thinking`; `ok` false
  for never, unset, and for a thinking mode this version does not know.
- A model marked always-thinking that still lists `effort_levels` is clamped
  like any other, and `Reasoning` reports true for it with the model's own
  default, so the clamp is reached. Only always-thinking models with no
  levels report false: there is nothing there to choose.
- `Encoding` reports a provider's declared request encoding; `SetCompress`
  installs gzip from the core, or the caller's compressor for anything else,
  and clears the client's compressor for a provider that declares none.

Reading a catalog pulls in `charm.land/catwalk/v3` and its
`github.com/charmbracelet/x/etag` requirement. modelcatalog is an optional
package of the root module, so a v2 program that never imports it links
neither, and brotli stays the caller's dependency (this package never
imports `transport/brotli`). Its tests run with the rest of the root
module: `go test ./modelcatalog/...` from the repository root.