package benchfixture

import "testing"

// BenchmarkStepBody builds one recorded step reply as it goes on the
// wire, as the session harness's fake server does once per step.
func BenchmarkStepBody(b *testing.B) {
	for _, api := range []string{ChatCompletions, Messages} {
		b.Run(api, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				body := Step(api, 1).Body()
				b.SetBytes(int64(len(body)))
			}
		})
	}
}
