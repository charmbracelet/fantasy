package hyper

import (
	"strconv"

	"charm.land/fantasy/v2"
)

// Prism router headers, set on responses from Prism models. The savings
// are known only once the request is served, so streams send them as
// trailers.
const (
	HeaderModelID       = "X-Prism-Model-Id"
	HeaderModelName     = "X-Prism-Model-Name"
	HeaderEffortID      = "X-Prism-Model-Effort-Id"
	HeaderEffortName    = "X-Prism-Model-Effort-Name"
	HeaderCreditSavings = "X-Prism-Hypercredit-Savings"
	HeaderDollarSavings = "X-Prism-Dollar-Savings"
)

// Route is what Prism reports about a request it routed. Zero fields were
// not reported; savings are nil when absent.
type Route struct {
	ModelID, ModelName   string
	EffortID, EffortName string
	CreditSavings        *float64
	DollarSavings        *float64
}

// Prism reads the routing headers of a response, from the Info of
// EventStart and EventFinish or from fantasy.Response.Info, which holds
// both. ok is false for responses not served through a Prism model.
func Prism(info fantasy.ResponseInfo) (r Route, ok bool) {
	r.ModelID = info.Header.Get(HeaderModelID)
	r.ModelName = info.Header.Get(HeaderModelName)
	r.EffortID = info.Header.Get(HeaderEffortID)
	r.EffortName = info.Header.Get(HeaderEffortName)
	r.CreditSavings = savings(info, HeaderCreditSavings)
	r.DollarSavings = savings(info, HeaderDollarSavings)
	return r, r != Route{}
}

// savings reads a trailer, falling back to a header for unstreamed replies.
func savings(info fantasy.ResponseInfo, name string) *float64 {
	v := info.Trailer.Get(name)
	if v == "" {
		v = info.Header.Get(name)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return nil
	}
	return &f
}
