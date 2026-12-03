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
	guard := "if err := opts.OnStepFinish(result.StepResult); err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}"
	rejectsAgentMutation(t, "agent.go", guard,
		"_ = opts.OnStepFinish(result.StepResult)",
		"TestStreamPropagatesStepPersistenceErrors",
		"step persistence failure concealed")
}

func TestStreamRefusesUnsavedStepStart(t *testing.T) {
	down := errors.New("window opening not saved")
	calls, starts := 0, 0
	model := &mockLanguageModel{streamFunc: func(context.Context, Call) (StreamResponse, error) {
		calls++
		return func(yield func(StreamPart) bool) {
			yield(StreamPart{Type: StreamPartTypeFinish, FinishReason: FinishReasonStop})
		}, nil
	}}
	result, err := NewAgent(model).Stream(t.Context(), AgentStreamCall{
		Prompt: "question",
		OnStepStart: func(number int) error {
			starts++
			if number != 0 {
				t.Fatalf("first step numbered %d", number)
			}
			return down
		},
	})
	if !errors.Is(err, down) || result != nil || calls != 0 || starts != 1 {
		t.Fatalf("unsaved step started: result=%v err=%v calls=%d starts=%d", result, err, calls, starts)
	}
}

func TestStepStartAssertionRejectsIgnoredErrors(t *testing.T) {
	guard := "if err := opts.OnStepStart(stepNumber); err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}"
	rejectsAgentMutation(t, "agent.go", guard,
		"_ = opts.OnStepStart(stepNumber)",
		"TestStreamRefusesUnsavedStepStart", "unsaved step started")
}

func rejectsAgentMutation(t *testing.T, file, from, to, test, marker string) {
	t.Helper()
	path, err := filepath.Abs(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), from) != 1 {
		t.Fatal("mutation anchor changed")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, file)
	broken := strings.Replace(string(raw), from, to, 1)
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
		"-overlay="+manifest, "-run=^"+test+"$", ".")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), marker) ||
		!strings.Contains(string(out), "--- FAIL: "+test) {
		t.Fatalf("behavioral assertion did not catch mutation: %v\n%s", err, out)
	}
}
