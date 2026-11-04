package fantasy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStreamPropagatesStepPersistenceErrors(t *testing.T) {
	down := errors.New("journal unavailable")
	calls := 0
	model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
		calls++
		return func(yield func(StreamPart) bool) {
			if !yield(StreamPart{Type: StreamPartTypeTextStart, ID: "text"}) {
				return
			}
			if !yield(StreamPart{Type: StreamPartTypeTextDelta, ID: "text", Delta: "answer"}) {
				return
			}
			if !yield(StreamPart{Type: StreamPartTypeTextEnd, ID: "text"}) {
				return
			}
			yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop})
		}, nil
	}}
	result, err := NewAgent(model).Stream(t.Context(), AgentStreamCall{
		Prompt:       "question",
		OnStepFinish: func(StepResult) error { return down },
	})
	if !errors.Is(err, down) || result != nil || calls != 1 {
		t.Fatalf("step persistence failure concealed: result=%v err=%v calls=%d", result, err, calls)
	}
}

func TestStepPersistenceAssertionRejectsIgnoredErrors(t *testing.T) {
	path, err := filepath.Abs("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	guard := "if err := opts.OnStepFinish(result.StepResult); err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}"
	if strings.Count(string(raw), guard) != 1 {
		t.Fatal("step guard no longer matches")
	}
	broken := strings.Replace(string(raw), guard, "_ = opts.OnStepFinish(result.StepResult)", 1)
	dir := t.TempDir()
	source := filepath.Join(dir, "agent.go")
	if err := os.WriteFile(source, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{path: source}})
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(manifest, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1",
		"-overlay="+manifest, "-run=^TestStreamPropagatesStepPersistenceErrors$", ".")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "step persistence failure concealed") ||
		!strings.Contains(string(out), "--- FAIL: TestStreamPropagatesStepPersistenceErrors") {
		t.Fatalf("persistence assertion did not catch ignored callback errors: %v\n%s", err, out)
	}
}
