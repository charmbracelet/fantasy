# Context management: host integration seams

The branch also supports OpenAI Responses compaction, OpenRouter context
compression, and Anthropic context management through Bedrock and Vertex.
The host chooses a policy for each provider: these features do not all
return the same checkpoint. None requires Keel or Carrie.

OpenAI's `ResponsesProviderOptions.ContextManagement` requests threshold
compaction; `Compact` requests it now. Its opaque item has no readable
summary. `openai.CheckpointFromReasoning` and `ReasoningPart` preserve that
item across storage and replay even when its reasoning text is empty. An
application that drops empty reasoning will lose it. OpenRouter's
`ContextCompression` configures a provider plugin; it does not return a
checkpoint with the same contract. See the provider files and tests.

`contextmanagement.Project(history, destination)` proposes the suffix from
the latest provider block and keeps later content in order. Pass
`anthropic.Name` for a destination that accepts Anthropic compaction blocks
or `openai.Name` for OpenAI Responses. If the latest block belongs to a
different provider, the helper returns the entire history with
`found == false`, even if an older block matches. The host can then rebuild
the prompt from its journal or use its own checkpoint. Pass history
without system messages and validate the provider result and boundary before
using any proposed view. Crush owns its cut, preview and undo.

For a direct provider call, `fantasy.ToolDefinition` uses the same tool
schema conversion as the agent. Stream step-start and step-finish callback
errors now stop the run, allowing the host to refuse continuation after a
failed durable write.

This branch exposes Anthropic's API. It does not change Crush or enable any
edit by default. The host owns session storage, policy, checkpoint adoption,
and the user experience. The comparison below refers to
[Crush PR 4059](https://github.com/charmbracelet/crush/pull/4059) at
`c203377fe77ea434d3d06d96d5280d187fbf5f24`.

## Request and observation

`ProviderOptions.ContextManagement` sends clearing or threshold compaction
edits. `ProviderOptions.Compaction` requests an on-demand summary instead of
an ordinary reply. See `providers/anthropic/context_management.go` for fields,
beta flags and incompatible combinations.

Set Anthropic's `ProviderOptions.Compaction` or OpenAI's
`ResponsesProviderOptions.Compact` on a dedicated one-shot request that
expects a provider checkpoint. Keep these options out of shared
`provider_options`. Crush passes ordinary turn options to its automatic
summarizer, which expects prose and appends its own ledger and footer.
An inherited on-demand option can replace an ordinary reply with a provider
block or leave the summarizer with only its own appendix and footer.

In Crush, the ordinary turn receives provider options in
`internal/agent/agent.go` (`AgentStreamCall.ProviderOptions`). Its local
`compaction.Prune` already replaces stale results in the request view. Choose
one tool-result clearing policy or explicitly design their interaction:
server-side clearing can erase Crush's skeletons, including spill pointers.
Anthropic's separate thinking edit has no corresponding policy in that PR.

The provider returns `ContextManagementMetadata` in response or step
provider metadata. `AppliedEdits` and `Iterations` report API activity and
usage when the API supplies them. A host may surface these; they are not a
replacement for Crush's checkpoint lifecycle events. In particular,
threshold compaction may happen inside an ordinary request, outside Crush's
`runSummarize`, so existing preview, hooks and ledger handling do not fire
automatically.

## Persist and replay a provider block

Anthropic compaction blocks arrive as `fantasy.ReasoningContent`, with the
opaque block and beta in `CompactionMetadata`. Ordinary reasoning is not a
compaction. In an `AgentStream` call, capture it in `OnReasoningEnd`, not a
delta callback:

```go
checkpoint, isCompaction := anthropic.CheckpointFromReasoning(reasoning)
if isCompaction {
    // Stage checkpoint with the host's session and cut information.
    // Persist the entire checkpoint as JSON, including Block and Beta.
}
```

`CompactionCheckpoint` and `CheckpointFromReasoning` are in
`providers/anthropic/checkpoint.go`. After restoring the JSON,
`checkpoint.ReasoningPart()` returns a part for a later prompt. It checks
the block's type and that a
beta is present; it does not validate the provider's signature or decide
whether a summary is safe to adopt. The host must check for an incomplete or
empty response, finish status and errors before changing the session pointer.
Put the part at the boundary required by the API, keep the tail in order,
and retain the threshold edit on later requests when replaying a threshold
block. On-demand compaction cannot follow a threshold block in this branch.
`anthropic.ResumeThresholdCompaction` offers Carrie's restart behavior as an
explicit host call: it adds the default threshold edit if a threshold block
is present and the edit is missing, without mutating existing options. It
does not restore a custom trigger or instructions; store those separately.
It refuses to combine a carried threshold block with on-demand compaction.

Crush's `OnReasoningEnd` currently persists known reasoning signatures and
ordinary OpenAI Responses reasoning metadata.
`internal/message/content.go` reconstructs those fields. The Anthropic and
OpenAI compaction payloads each need their own storage and replay path.
Store each complete provider block in order alongside Crush's cut and
verbatim tail, and reconstruct the part at the same position on replay.
Verify that restart, preview acceptance, and undo each replay the checkpoint
and tail selected by the active session pointers. Saving only `Text` loses
the provider payload. A raw `LanguageModel.Stream` consumer can construct a
`ReasoningContent` from its accumulated deltas and the metadata on the
matching reasoning-end event.

## Checkpoint ownership

Crush chooses a turn boundary, summarizes the older region, retains a
verbatim tail, and owns preview, accept, discard, undo, hooks, transcript and
ledger decay. Fantasy does none of those. A future on-demand integration
would need to feed the selected region to Anthropic and coordinate that
provider block with all of those operations. Test the provider's boundary
and prompt requirements with the retained tail before adopting this design;
this branch does not demonstrate that end-to-end Crush workflow.

The focused test `TestCheckpointStreamStorageAndRequest` exercises an
agent stream, JSON storage and a captured follow-up request. It does not
test Crush's database, UI, undo, hooks, or a live Anthropic request. At the
inspected revision, Crush PR 4059 pins Fantasy `v0.48.3` and uses its own
compaction path. A Crush integration of these provider checkpoints needs
a Fantasy dependency update and end-to-end tests.
