package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// SlowTests covers process-lifecycle tests that wait on real signals and child
// processes and pipeline tests in a separate Go module.
type SlowTests struct{ sw.Base }

func (p SlowTests) ShortHelp() string {
	return "pre-push: the full go test suite, including the process-lifecycle tests, and the .sparkwing pipeline tests"
}

func (p SlowTests) Help() string { return p.ShortHelp() }

func (SlowTests) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run locally", Command: "sparkwing run slow-tests"},
	}
}

func (SlowTests) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	sw.Job(plan, run.Pipeline, &SlowTestsJob{})
	return nil
}

// SlowTestsJob runs every Go test without -short, then the pipeline module's tests.
type SlowTestsJob struct{ sw.Base }

func (j *SlowTestsJob) Work(w *sw.Work) (*sw.WorkStep, error) {
	test := sw.Step(w, "test", j.test)
	sw.Step(w, "pipeline-test", j.pipelineTest).Needs(test)
	return nil, nil
}

func (SlowTestsJob) pipelineTest(ctx context.Context) error {
	_, err := sw.Bash(ctx, "go -C .sparkwing test ./...").Run()
	return err
}

func (SlowTestsJob) test(ctx context.Context) error {
	_, err := sw.Bash(ctx, "go test ./...").Run()
	return err
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("SlowTests", func() sw.Pipeline[sw.NoInputs] { return &SlowTests{} })
}
