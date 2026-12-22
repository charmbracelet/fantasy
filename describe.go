package fantasy

// Description says what a Model sends requests to, for logs, telemetry
// and errors raised outside the api packages. The model name is not part
// of it: that is per Request.
type Description struct {
	// Provider is who serves the API ("openrouter", "bedrock", "azure"),
	// when an adapter says so (Adapter.Name); empty for a bare api client,
	// which knows only its BaseURL.
	Provider string
	API      string // wire API, as in Error.API and ProducerOf
	BaseURL  string
}

// Describer is implemented by models that know what they talk to, such
// as the api clients.
type Describer interface {
	Describe() Description
}

// Describe returns the Description of m or of the first Describer under
// it. Middleware exposes the model it wraps with an Unwrap() Model
// method, as WithRetry and WithIdleTimeout do, so wrappers need not
// forward Describe (or any later optional interface) themselves. A
// wrapper with neither method, such as a ModelFunc, ends the walk and
// Describe returns the zero value.
func Describe(m Model) Description {
	for m != nil {
		if d, ok := m.(Describer); ok {
			return d.Describe()
		}
		u, ok := m.(interface{ Unwrap() Model })
		if !ok {
			break
		}
		m = u.Unwrap()
	}
	return Description{}
}
