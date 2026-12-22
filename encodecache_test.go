package fantasy

import (
	"testing"
	"time"

	"charm.land/fantasy/v2/internal/encstate"
)

// cacheable is a model whose encoder can use an EncodeCache.
type cacheable struct{ Model }

func (cacheable) EncodeState() encstate.State { return "mine" }

func TestNewEncodeCache(t *testing.T) {
	for _, m := range []Model{nil, idModel("a"), WithRetry(fast)(idModel("a"))} {
		if c := NewEncodeCache(m); c != nil {
			t.Errorf("%T: a cache for a model that cannot use one", m)
		}
	}
	c := cacheable{idModel("a")}
	for _, m := range []Model{c, Wrap(c, WithRetry(fast), WithIdleTimeout(IdleTimeout{First: time.Second}))} {
		ec := NewEncodeCache(m)
		if st, _, ok := (*encstate.Cache)(ec).Lock(); !ok || st != "mine" {
			t.Errorf("%T: state %v, ok %v", m, st, ok)
		}
	}
	// The zero value is valid and holds no state.
	if st, _, ok := (*encstate.Cache)(new(EncodeCache)).Lock(); !ok || st != nil {
		t.Errorf("zero cache: state %v, ok %v", st, ok)
	}
}
