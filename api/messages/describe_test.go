package messages

import (
	"testing"

	"charm.land/fantasy/v2"
)

func TestDescribe(t *testing.T) {
	m := fantasy.Wrap(New("k"), fantasy.WithRetry(fantasy.RetryPolicy{}), fantasy.WithIdleTimeout(fantasy.IdleTimeout{First: 1, Between: 1}))
	if got := fantasy.Describe(m); got != (fantasy.Description{API: API, BaseURL: DefaultBaseURL}) {
		t.Fatalf("%+v", got)
	}
}
