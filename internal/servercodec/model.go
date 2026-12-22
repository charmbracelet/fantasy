package servercodec

import (
	"strings"

	"charm.land/fantasy/v2"
)

// SetModel makes model the one req calls, and carries the reasoning and
// provider blocks of req's history that api made for the old model over to
// it. A client converter replays those only to the model their Producer
// names, so changing Request.Model alone would silently drop them. What
// another API or model made keeps its Producer, and so does an app's "#tag".
func SetModel(req *fantasy.Request, api, model string) {
	if req == nil {
		return
	}
	from, to := fantasy.ProducerOf(api, req.Model), fantasy.ProducerOf(api, model)
	req.Model = model
	for i := range req.Messages {
		restamp(req.Messages[i].Parts, from, to)
	}
}

func restamp(parts []fantasy.Part, from, to string) {
	for i := range parts {
		p := &parts[i]
		if p.Reasoning != nil {
			p.Reasoning.Producer = renamed(p.Reasoning.Producer, from, to)
		}
		if p.Provider != nil {
			p.Provider.Producer = renamed(p.Provider.Producer, from, to)
		}
		if p.ToolResult != nil {
			restamp(p.ToolResult.Parts, from, to)
		}
	}
}

// renamed is producer with from replaced by to, its "#tag" kept.
func renamed(producer, from, to string) string {
	if tag, ok := strings.CutPrefix(producer, from); ok && (tag == "" || tag[0] == '#') {
		return to + tag
	}
	return producer
}
