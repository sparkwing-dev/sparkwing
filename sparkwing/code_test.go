package sparkwing

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	sdkserve "github.com/sparkwing-dev/sparkwing/sparkwing/runtime"
)

func TestCodeNameFailsOutsideAJob(t *testing.T) {
	if name, err := CodeName(t.Context()); name != "" || err == nil {
		t.Fatalf("CodeName = %q, %v", name, err)
	}
}

type builtPlanOperations struct {
	sdkOperations
	plan *Plan
}

func (o builtPlanOperations) Plan(context.Context, string, map[string]string, nodeproto.RunContext) (any, nodeproto.PlanDoc, error) {
	return o.plan, planDocument(o.plan), nil
}

func serveCodeName(t *testing.T, plan *Plan, request string) {
	t.Helper()
	input, write := io.Pipe()
	read, output := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdkserve.Serve(context.Background(), input, output, sdkserve.Config{Operations: builtPlanOperations{plan: plan}})
		_ = output.Close()
	}()
	replies := bufio.NewScanner(read)
	for _, line := range []string{
		`{"id":"h","op":"hello","protocol":2,"engine":{"version":"v0"},"runner":{"name":"r","type":"t","labels":[]},"binding":{"run_id":"r","job_id":"j","code_name":"stored-name","routes":{"url":"http://127.0.0.1:1","bearer":"b"}}}`,
		`{"id":"p","op":"plan","pipeline":"fixture","args":{},"run":{"run_id":"r","pipeline":"fixture"}}`,
		request,
	} {
		if _, err := io.WriteString(write, line+"\n"); err != nil {
			t.Fatal(err)
		}
		var reply nodeproto.Reply
		for reply.ID == "" {
			if !replies.Scan() {
				t.Fatalf("no reply to %s: %v", line, replies.Err())
			}
			if err := json.Unmarshal(replies.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
		}
		if !reply.OK {
			t.Fatalf("%s: %v", line, reply.Error)
		}
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, read) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCodeNameReturnsTheNameInAStepBody(t *testing.T) {
	plan := NewPlan()
	var name string
	var failure error
	Job(plan, "j", func(ctx context.Context) error {
		name, failure = CodeName(ctx)
		return nil
	})
	serveCodeName(t, plan, `{"id":"s","op":"run_step","job":"j","step":"run","attempt":1,"settled":[]}`)
	if name != "stored-name" || failure != nil {
		t.Fatalf("CodeName in the body = %q, %v", name, failure)
	}
}

func TestCodeNameReturnsTheNameInSkipIf(t *testing.T) {
	plan := NewPlan()
	var name string
	var failure error
	Job(plan, "j", func(context.Context) error { return nil }).SkipIf(func(ctx context.Context) bool {
		name, failure = CodeName(ctx)
		return false
	})
	serveCodeName(t, plan, `{"id":"e","op":"eval","closure":"j/skip/0"}`)
	if name != "stored-name" || failure != nil {
		t.Fatalf("CodeName in SkipIf = %q, %v", name, failure)
	}
}
