package agent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// eventSignature renders an Event with every field a caller can observe,
// so comparing signatures compares delivered events.
func eventSignature(e Event) string {
	switch ev := e.(type) {
	case ToolStart:
		return fmt.Sprintf("ToolStart id=%s name=%s input=%s invalid=%v", ev.Call.ID, ev.Call.Name, ev.Call.Input, ev.Call.Invalid)
	case ToolRepaired:
		return fmt.Sprintf("ToolRepaired original=%s/%s input=%s repaired=%s/%s input=%s",
			ev.Original.ID, ev.Original.Name, ev.Original.Input, ev.Repaired.ID, ev.Repaired.Name, ev.Repaired.Input)
	case ToolWaiting:
		return fmt.Sprintf("ToolWaiting id=%s request=%v", ev.CallID, ev.Request)
	case ToolRunning:
		return fmt.Sprintf("ToolRunning id=%s", ev.CallID)
	case ToolDone:
		return fmt.Sprintf("ToolDone id=%s name=%s input=%s invalid=%v err=%v halt=%v isErr=%v text=%q meta=%v",
			ev.Call.ID, ev.Call.Name, ev.Call.Input, ev.Call.Invalid, ev.Err, errorsIsHalt(ev.Err), ev.Result.IsError, resultText(ev.Result), ev.Meta)
	default:
		return fmt.Sprintf("%T", ev)
	}
}

func errorsIsHalt(err error) bool { return errors.Is(err, ErrHalt) }

func stateForCalls(calls []fantasy.ToolCall) *State {
	parts := make([]fantasy.Part, len(calls))
	for i, c := range calls {
		parts[i] = fantasy.ToolCallPart(c)
	}
	pending := append([]fantasy.ToolCall(nil), calls...)
	return &State{
		Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: parts}},
		Pending:  pending,
	}
}

type syncScenario struct {
	name string
	// setup builds a fresh agent, context and calls for one path.
	setup func() (*Agent, context.Context, []fantasy.ToolCall)
	// stopAfter is the zero-based yielded event index at which yield
	// returns false; negative yields true for every event.
	stopAfter int
	// wantPanic, when set, expects the yield callback to panic with it.
	wantPanic any
}

type syncResult struct {
	batch      Batch
	events     []string
	state      *State
	applyErr   error
	panicked   any
	panicValue any
}

func runSyncPath(t *testing.T, sc syncScenario, slow bool) syncResult {
	t.Helper()
	a, ctx, calls := sc.setup()
	var res syncResult
	yield := func(e Event) bool {
		res.events = append(res.events, eventSignature(e))
		if sc.wantPanic != nil {
			panic(sc.wantPanic)
		}
		n := len(res.events) - 1
		return sc.stopAfter < 0 || n < sc.stopAfter
	}
	func() {
		defer func() { res.panicked = recover() }()
		if slow {
			res.batch = a.runToolsMany(ctx, calls, yield)
		} else {
			res.batch = a.RunTools(ctx, calls, yield)
		}
	}()
	if res.panicked != nil {
		return res
	}
	s := stateForCalls(calls)
	err := s.Apply(res.batch)
	res.state = s
	res.applyErr = err
	return res
}

func TestRunToolsFastPathEqualsGoroutinePath(t *testing.T) {
	mkAgent := func(tool Tool, policy func(context.Context, fantasy.ToolCall) Decision, confirm func(context.Context, fantasy.ToolCall, any) error, repair func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool)) *Agent {
		a := &Agent{Tools: []Tool{tool}, Policy: policy, Confirm: confirm, Repair: repair}
		return a
	}
	one := func(c fantasy.ToolCall) []fantasy.ToolCall { return []fantasy.ToolCall{c} }
	plain := func(name string, run RunFunc) Tool { return Tool{Name: name, Run: run} }

	scenarios := []syncScenario{
		{
			name: "policy deny",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("rm", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("denied tool ran")
					return Result{}, nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					return Decision{Verdict: Deny, Reason: "blocked by hook"}
				}, nil, nil)
				return a, context.Background(), one(call("1", "rm", `{"path":"/"}`))
			},
		},
		{
			name: "policy deny halt",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("rm", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("denied tool ran")
					return Result{}, nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					return Decision{Verdict: Deny, Reason: "no deleting root", Halt: true}
				}, nil, nil)
				return a, context.Background(), one(call("1", "rm", `{"path":"/"}`))
			},
		},
		{
			name: "policy rewrites input",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(_ context.Context, c fantasy.ToolCall) (Result, error) {
					return Text("saw " + string(c.Input)), nil
				}), func(_ context.Context, c fantasy.ToolCall) Decision {
					return Decision{Input: []byte(`{"path":"rewritten"}`)}
				}, nil, nil)
				return a, context.Background(), one(call("1", "view", `{"path":"orig"}`))
			},
		},
		{
			name: "policy invalid input",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("tool ran after invalid policy input")
					return Result{}, nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					return Decision{Input: []byte(`["not","object"]`)}
				}, nil, nil)
				return a, context.Background(), one(call("1", "view", `{"path":"orig"}`))
			},
		},
		{
			name: "policy defer",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("deploy", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("deferred tool ran")
					return Result{}, nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					return Decision{Verdict: Defer}
				}, nil, nil)
				return a, context.Background(), one(call("1", "deploy", `{}`))
			},
		},
		{
			name: "policy cancel",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx, cancel := context.WithCancel(context.Background())
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("tool ran after cancel in policy")
					return Result{}, nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					cancel()
					return Decision{}
				}, nil, nil)
				return a, ctx, one(call("1", "view", `{"path":"x"}`))
			},
		},
		{
			name: "confirm allow",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("edit", func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
					if err := Confirm(ctx, "diff for "+string(c.Input)); err != nil {
						return Result{}, err
					}
					return Result{Parts: []fantasy.Part{fantasy.TextPart("edited")}, Meta: "meta"}, nil
				}), nil, func(_ context.Context, _ fantasy.ToolCall, req any) error {
					if req != "diff for {}" {
						t.Errorf("confirm request %v", req)
					}
					return nil
				}, nil)
				return a, context.Background(), one(call("1", "edit", `{}`))
			},
		},
		{
			name: "confirm deny",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("edit", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					if err := Confirm(ctx, "diff"); err != nil {
						return Result{}, err
					}
					return Text("edited"), nil
				}), nil, func(context.Context, fantasy.ToolCall, any) error {
					return ErrDenied
				}, nil)
				return a, context.Background(), one(call("1", "edit", `{}`))
			},
		},
		{
			name: "confirm from context",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx := WithConfirmer(context.Background(), func(context.Context, any) error {
					return nil
				})
				a := mkAgent(plain("edit", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					if err := Confirm(ctx, "diff"); err != nil {
						return Result{}, err
					}
					return Text("edited"), nil
				}), nil, nil, nil)
				return a, ctx, one(call("1", "edit", `{}`))
			},
		},
		{
			name: "confirm no confirmer",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("edit", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					if err := Confirm(ctx, "diff"); err != nil {
						return Result{}, err
					}
					return Text("edited"), nil
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "edit", `{}`))
			},
		},
		{
			name: "confirm panic",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("edit", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					if err := Confirm(ctx, "diff"); err != nil {
						return Result{}, err
					}
					return Text("edited"), nil
				}), nil, func(context.Context, fantasy.ToolCall, any) error {
					panic("confirmer bug")
				}, nil)
				return a, context.Background(), one(call("1", "edit", `{}`))
			},
		},
		{
			name: "cancel mid-tool",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx, cancel := context.WithCancel(context.Background())
				a := mkAgent(plain("block", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					cancel()
					<-ctx.Done()
					return Result{}, ctx.Err()
				}), nil, nil, nil)
				return a, ctx, one(call("1", "block", `{}`))
			},
		},
		{
			name: "external cancel mid-tool",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx, cancel := context.WithCancel(context.Background())
				started := make(chan struct{})
				go func() {
					<-started
					cancel()
				}()
				a := mkAgent(plain("block", func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
					close(started)
					<-ctx.Done()
					return Result{}, ctx.Err()
				}), nil, nil, nil)
				return a, ctx, one(call("1", "block", `{}`))
			},
		},
		{
			name: "tool returns error",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("boom", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Result{Parts: []fantasy.Part{fantasy.TextPart("partial")}, Meta: "m"}, fmt.Errorf("tool exploded")
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "boom", `{}`))
			},
		},
		{
			name: "tool returns error no parts",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("boom", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Result{}, fmt.Errorf("tool exploded")
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "boom", `{}`))
			},
		},
		{
			name: "tool halts",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("stop", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Result{}, fmt.Errorf("hook said stop: %w", ErrHalt)
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "stop", `{}`))
			},
		},
		{
			name: "ctx already canceled",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("tool ran with canceled ctx")
					return Result{}, nil
				}), nil, nil, nil)
				return a, ctx, one(call("1", "view", `{"path":"x"}`))
			},
		},
		{
			name: "ctx already deadline exceeded",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
				defer cancel()
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("tool ran with expired ctx")
					return Result{}, nil
				}), nil, nil, nil)
				return a, ctx, one(call("1", "view", `{"path":"x"}`))
			},
		},
		{
			name: "tool panic",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("boom", func(context.Context, fantasy.ToolCall) (Result, error) {
					panic("kaboom")
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "boom", `{}`))
			},
		},
		{
			name: "policy panic",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Text("ok"), nil
				}), func(context.Context, fantasy.ToolCall) Decision {
					panic("policy bug")
				}, nil, nil)
				return a, context.Background(), one(call("1", "view", `{}`))
			},
		},
		{
			name: "invalid call no repair",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Text("ok"), nil
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "nope", `{}`))
			},
		},
		{
			name: "nil run stays pending",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(Tool{Name: "ask_user"}, nil, nil, nil)
				return a, context.Background(), one(call("1", "ask_user", `{"q":"?"}`))
			},
		},
		{
			name: "repair",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(_ context.Context, c fantasy.ToolCall) (Result, error) {
					return Text("view " + string(c.Input)), nil
				}), nil, nil, fixJSON)
				return a, context.Background(), one(call("1", "view", `{"path":`))
			},
		},
		{
			name: "repair declined",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					t.Error("declined repair ran")
					return Result{}, nil
				}), nil, nil, func(_ context.Context, c fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
					return c, false
				})
				return a, context.Background(), one(call("1", "view", `{"path":`))
			},
		},
		{
			name: "repair panic",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Text("ok"), nil
				}), nil, nil, func(context.Context, fantasy.ToolCall, error) (fantasy.ToolCall, bool) {
					panic("repairer bug")
				})
				return a, context.Background(), one(call("1", "view", `{"path":`))
			},
		},
		{
			name: "yield panics at ToolStart",
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := mkAgent(plain("view", func(context.Context, fantasy.ToolCall) (Result, error) {
					return Text("ok"), nil
				}), nil, nil, nil)
				return a, context.Background(), one(call("1", "view", `{}`))
			},
			wantPanic: "yield bug",
		},
	}

	// A simple tool that ignores ctx: used to exercise a false yield at
	// each event index, including the confirm event sequence.
	simpleTool := Tool{Name: "view", Parallel: true, Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{Parts: []fantasy.Part{fantasy.TextPart("ok")}, Meta: "m"}, nil
	}}
	confirmTool := Tool{Name: "edit", Parallel: true, Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		if err := Confirm(ctx, "diff"); err != nil {
			return Result{}, err
		}
		return Text("edited"), nil
	}}
	waitTool := Tool{Name: "wait", Parallel: true, Run: func(ctx context.Context, _ fantasy.ToolCall) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	for i := range 5 {
		idx := i
		scenarios = append(scenarios, syncScenario{
			name:      fmt.Sprintf("simple yield false at event %d", idx),
			stopAfter: idx,
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				return &Agent{Tools: []Tool{simpleTool}}, context.Background(), one(call("1", "view", `{}`))
			},
		})
		scenarios = append(scenarios, syncScenario{
			name:      fmt.Sprintf("confirm yield false at event %d", idx),
			stopAfter: idx,
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				a := &Agent{Tools: []Tool{confirmTool}, Confirm: func(context.Context, fantasy.ToolCall, any) error { return nil }}
				return a, context.Background(), one(call("1", "edit", `{}`))
			},
		})
	}
	for _, stop := range []int{0, 1} {
		scenarios = append(scenarios, syncScenario{
			name:      fmt.Sprintf("wait yield false at event %d", stop),
			stopAfter: stop,
			setup: func() (*Agent, context.Context, []fantasy.ToolCall) {
				return &Agent{Tools: []Tool{waitTool}}, context.Background(), one(call("1", "wait", `{}`))
			},
		})
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			slow := runSyncPath(t, sc, true)
			fast := runSyncPath(t, sc, false)
			if sc.wantPanic != nil {
				if slow.panicked != sc.wantPanic || fast.panicked != sc.wantPanic {
					t.Fatalf("panic slow=%v fast=%v, want %v", slow.panicked, fast.panicked, sc.wantPanic)
				}
				if slow.panicked != nil {
					return
				}
			}
			if slow.panicked != nil || fast.panicked != nil {
				t.Fatalf("unexpected panic slow=%v fast=%v", slow.panicked, fast.panicked)
			}
			if !reflect.DeepEqual(slow.events, fast.events) {
				t.Errorf("events differ:\n slow: %v\n fast: %v", slow.events, fast.events)
			}
			if slow.applyErr != nil || fast.applyErr != nil {
				t.Errorf("Apply err slow=%v fast=%v", slow.applyErr, fast.applyErr)
			}
			if !reflect.DeepEqual(slow.batch, fast.batch) {
				t.Errorf("batch differs:\n slow: %+v\n fast: %+v", slow.batch, fast.batch)
			}
			if !reflect.DeepEqual(slow.state, fast.state) {
				t.Errorf("state differs:\n slow: %+v\n fast: %+v", slow.state, fast.state)
			}
		})
	}
}
