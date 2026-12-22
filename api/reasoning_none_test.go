package api_test

import (
	"errors"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
)

// TestNoneWithBudgetRejected: turning thinking off and giving it a budget
// is refused by every converter, not settled five ways.
func TestNoneWithBudgetRejected(t *testing.T) {
	for api, convert := range map[string]func(*fantasy.Request) error{
		chatcompletions.API: func(r *fantasy.Request) error { _, err := chatcompletions.NewRequest(r, nil); return err },
		messages.API:        func(r *fantasy.Request) error { _, err := messages.NewRequest(r, nil); return err },
		responses.API:       func(r *fantasy.Request) error { _, err := responses.NewRequest(r, nil); return err },
		generatecontent.API: func(r *fantasy.Request) error { _, err := generatecontent.NewRequest(r, nil); return err },
		converse.API:        func(r *fantasy.Request) error { _, err := converse.NewRequest(r, nil); return err },
	} {
		r := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}}
		if err := convert(r); err != nil {
			t.Errorf("%s: EffortNone alone: %v", api, err)
		}
		r.Reasoning.Budget = 1024
		var fe *fantasy.Error
		if err := convert(r); !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.API != api || fe.Param != "reasoning" {
			t.Errorf("%s: %v", api, err)
		}
	}
}
