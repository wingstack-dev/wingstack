package evals

// Measured is one model's measured spend, as the claude CLI reported it on a
// subscription. Figures are per sample and per canary probe, in USD.
type Measured struct {
	Model      string  `json:"model"`
	SampleLow  float64 `json:"sample_low_usd"`
	SampleHigh float64 `json:"sample_high_usd"`
	ProbeLow   float64 `json:"probe_low_usd,omitempty"`
	ProbeHigh  float64 `json:"probe_high_usd,omitempty"`
	Measured   string  `json:"measured"`
}

// measurements holds per-sample and per-probe rates from Claude Code runs.
// EstimateCost applies these rates to the sample count of the selected suite.
var measurements = []struct {
	names []string
	m     Measured
}{
	{[]string{"haiku", "claude-haiku-5-5"}, Measured{Model: "Haiku 5.5", SampleLow: 0.004, SampleHigh: 0.008, ProbeLow: 0.0015, ProbeHigh: 0.0026, Measured: "2026-11-25"}},
	{[]string{"sonnet", "claude-sonnet-5-5"}, Measured{Model: "Sonnet 5.5", SampleLow: 0.14, SampleHigh: 0.14, Measured: "2026-11-25"}},
	{[]string{"opus", "claude-opus-5-5"}, Measured{Model: "Opus 5.5", SampleLow: 0.15, SampleHigh: 0.23, Measured: "2026-11-25"}},
}

// Estimate is the cost forecast `run` prints before it calls a model.
type Estimate struct {
	Kind    string `json:"kind"`
	Cases   int    `json:"cases"`
	Samples int    `json:"samples_per_case"`
	Total   int    `json:"samples"`
	// Known is false when no figure was measured for the model; the low and
	// high fields are then zero and only the cap bounds the spend.
	Known     bool      `json:"known"`
	Basis     *Measured `json:"basis,omitempty"`
	LowUSD    float64   `json:"low_usd"`
	HighUSD   float64   `json:"high_usd"`
	CeilUSD   float64   `json:"ceiling_usd"`
	SampleCap float64   `json:"sample_budget_usd"`
}

// EstimateCost forecasts a run. The ceiling is what the per-sample budget
// allows in the worst case and holds for any model.
func EstimateCost(model string, cases, samples int, sampleBudget float64) Estimate {
	e := Estimate{Kind: "estimate", Cases: cases, Samples: samples, Total: cases * samples, SampleCap: sampleBudget}
	e.CeilUSD = float64(e.Total) * sampleBudget
	for _, row := range measurements {
		for _, n := range row.names {
			if n == model {
				m := row.m
				e.Known, e.Basis = true, &m
				e.LowUSD = float64(e.Total)*m.SampleLow + m.ProbeLow
				e.HighUSD = float64(e.Total)*m.SampleHigh + m.ProbeHigh
				e.CeilUSD += m.ProbeHigh
				return e
			}
		}
	}
	return e
}
