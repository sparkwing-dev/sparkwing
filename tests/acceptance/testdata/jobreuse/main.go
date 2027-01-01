// Pipelines for the job reuse acceptance scenarios. The test writes settings.go beside this file
// with the constants outside (a directory outside the checkout) and variant; a changed pipeline
// also sets checkResult there.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// reusable is the only place these pipelines declare that a job's result may be reused. The
// author's value is the job's name and the current content of the outside file "author-value".
func reusable(job *sw.JobNode, parts ...func() string) *sw.JobNode {
	return job.Memo(func(context.Context) (sw.MemoValue, error) {
		values := []any{job.ID(), setting("author-value")}
		for _, part := range parts {
			values = append(values, part())
		}
		return sw.MemoKey(values...), nil
	})
}

func ran(line string) error {
	file, err := os.OpenFile(filepath.Join(outside, "ran"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(line + "\n")
	return errors.Join(err, file.Close())
}

func setting(name string) string {
	body, err := os.ReadFile(filepath.Join(outside, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

func tracked(name string) string {
	body, err := os.ReadFile(name)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return strings.TrimSpace(string(body))
}

// signal and await pass one byte through a named pipe the test holds open, so two jobs order
// their work without polling.
func signal(name string) error {
	pipe, err := os.OpenFile(filepath.Join(outside, name), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	_, err = pipe.Write([]byte{1})
	return errors.Join(err, pipe.Close())
}

func await(ctx context.Context, name string) error {
	pipe, err := os.OpenFile(filepath.Join(outside, name), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	read := make(chan error, 1)
	go func() {
		_, err := pipe.Read(make([]byte, 1))
		read <- err
	}()
	select {
	case err := <-read:
		return errors.Join(err, pipe.Close())
	case <-ctx.Done():
		return fmt.Errorf("the other job never signalled %s, so the two jobs did not run at the same time: %w", name, context.Cause(ctx))
	}
}

var (
	checkResult error
	errChanged  = errors.New("the changed check fails")
)

type checkInputs struct {
	Target string `flag:"target" default:"first" desc:"what the check is aimed at"`
}

type check struct {
	sw.Base
	job string
}

func (c check) Plan(_ context.Context, plan *sw.Plan, _ checkInputs, _ sw.RunContext) error {
	reusable(sw.Job(plan, c.job, func(context.Context) error {
		return errors.Join(ran(c.job+" "+variant), checkResult)
	}))
	return nil
}

type value struct{ Text string }

type produce struct{ sw.Produces[value] }

func (produce) Work(w *sw.Work) (*sw.WorkStep, error) {
	return sw.Step(w, "produce", func(context.Context) (value, error) {
		text := setting("produce")
		if err := ran("produce " + text); err != nil {
			return value{}, err
		}
		if text == "fail" {
			return value{}, errors.New("produce was told to fail")
		}
		return value{Text: text}, nil
	}), nil
}

type consume struct{ From sw.Ref[value] }

func (c *consume) Work(w *sw.Work) (*sw.WorkStep, error) {
	return sw.Step(w, "consume", func(ctx context.Context) error {
		got, found := c.From.TryGet(ctx)
		if !found {
			return ran("consume nothing")
		}
		return ran("consume " + got.Text)
	}), nil
}

type chain struct{ sw.Base }

func (chain) Plan(_ context.Context, plan *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
	upstream := sw.Job(plan, "produce", &produce{})
	downstream := sw.Job(plan, "consume", &consume{From: sw.RefTo[value](upstream)}).Needs(upstream)
	reusable(downstream)
	return nil
}

type release struct{}

func (release) Work(w *sw.Work) (*sw.WorkStep, error) {
	build := sw.Step(w, "build", func(context.Context) error { return ran("build") })
	publish := sw.Step(w, "publish", func(context.Context) error { return ran("publish") }).Needs(build).
		SkipIf(func(context.Context) bool { return setting("publish") == "skip" })
	return publish, nil
}

type steps struct{ sw.Base }

func (steps) Plan(_ context.Context, plan *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
	reusable(sw.Job(plan, "release", release{}))
	return nil
}

type sharedTree struct{ sw.Base }

func (sharedTree) Plan(_ context.Context, plan *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
	sw.Job(plan, "change", func(ctx context.Context) error {
		if setting("change") != "yes" {
			return nil
		}
		if err := os.WriteFile("data.txt", []byte("changed by another job\n"), 0o600); err != nil {
			return err
		}
		err := errors.Join(signal("changed"), await(ctx, "read"))
		return errors.Join(err, os.WriteFile("data.txt", []byte("committed\n"), 0o600))
	}).Cores(0.25)
	reusable(sw.Job(plan, "read", func(ctx context.Context) error {
		if setting("change") != "yes" {
			return ran("read " + tracked("data.txt"))
		}
		if err := await(ctx, "changed"); err != nil {
			return err
		}
		return errors.Join(ran("read "+tracked("data.txt")), signal("read"))
	})).Cores(0.25)
	return nil
}

type selfChange struct{ sw.Base }

func (selfChange) Plan(_ context.Context, plan *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
	reusable(sw.Job(plan, "generate", func(context.Context) error {
		return errors.Join(ran("generate from "+tracked("data.txt")), os.WriteFile("data.txt", []byte("changed by the body\n"), 0o600))
	}), func() string { return tracked("data.txt") })
	return nil
}

func main() {
	sw.Register("check", func() sw.Pipeline[checkInputs] { return check{job: "check"} })
	sw.Register("check-again", func() sw.Pipeline[checkInputs] { return check{job: "check-again"} })
	sw.Register("chain", func() sw.Pipeline[sw.NoInputs] { return chain{} })
	sw.Register("steps", func() sw.Pipeline[sw.NoInputs] { return steps{} })
	sw.Register("shared-tree", func() sw.Pipeline[sw.NoInputs] { return sharedTree{} })
	sw.Register("self-change", func() sw.Pipeline[sw.NoInputs] { return selfChange{} })
	sw.Main()
}
