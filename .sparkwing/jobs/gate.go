package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// Gate is wingstack's pre-commit pipeline, ordered so the cheapest check fails
// first: gofmt, vet, build, tests, golangci-lint. The chain has no changelog
// or surface step because the repository states no stability promise yet.
type Gate struct{ sw.Base }

func (p Gate) ShortHelp() string {
	return "pre-commit gate: gofmt -l, go vet, go build, go test -short, golangci-lint"
}

func (p Gate) Help() string { return p.ShortHelp() }

func (Gate) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run locally", Command: "sparkwing run gate"},
	}
}

func (Gate) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	preflight := sw.Job(plan, "preflight", &gatePreflight{})
	sw.Job(plan, run.Pipeline, &GateJob{}).Needs(preflight).
		Cache(sw.Dir(".sparkwing/cache/golangci-lint", sw.KeyFromFile("go.mod")))
	return nil
}

type gatePreflight struct{ sw.Base }

// GateJob runs the checks that compile the tree.
type GateJob struct{ sw.Base }

// Paths in Bash are relative to the repo root, not .sparkwing/.
func (j *gatePreflight) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "gofmt", j.gofmt)
	return nil, nil
}

func (j *GateJob) Work(w *sw.Work) (*sw.WorkStep, error) {
	vetStep := sw.Step(w, "vet", j.vet)
	buildStep := sw.Step(w, "build", j.build).Needs(vetStep)
	testStep := sw.Step(w, "test", j.test).Needs(buildStep)
	sw.Step(w, "golangci-lint", j.golangciLint).Needs(testStep)
	return nil, nil
}

func (gatePreflight) gofmt(ctx context.Context) error {
	return sw.Bash(ctx, "gofmt -l cmd internal .sparkwing").MustBeEmpty("gofmt found unformatted files")
}

func (GateJob) vet(ctx context.Context) error {
	_, err := sw.Bash(ctx, "go vet ./...").Run()
	return err
}

func (GateJob) build(ctx context.Context) error {
	_, err := sw.Bash(ctx, "go build ./...").Run()
	return err
}

func (GateJob) test(ctx context.Context) error {
	_, err := sw.Bash(ctx, "go test -short ./...").Run()
	return err
}

// Heaviest check, so it runs last.
func (GateJob) golangciLint(ctx context.Context) error {
	return runGolangciLint(ctx)
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("Gate", func() sw.Pipeline[sw.NoInputs] { return &Gate{} })
}
