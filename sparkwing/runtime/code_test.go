package sdkserve

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type codeOperations struct {
	wireOperations
	answers chan string
}

func (f *codeOperations) answer(ctx context.Context) {
	name, err := CodeName(ctx)
	if err != nil {
		name += "error: " + err.Error()
	}
	f.answers <- name
}

func (f *codeOperations) Plan(ctx context.Context, _ string, _ map[string]string, _ nodeproto.RunContext) (any, nodeproto.PlanDoc, error) {
	f.answer(ctx)
	return struct{}{}, nodeproto.PlanDoc{Jobs: []nodeproto.JobSpec{}}, nil
}

func (f *codeOperations) RunStep(ctx context.Context, _ any, _ nodeproto.Request) (nodeproto.RunResult, error) {
	f.answer(ctx)
	return nodeproto.RunResult{Outcome: "success"}, nil
}

func (f *codeOperations) Eval(ctx context.Context, _ any, _ nodeproto.Request) (nodeproto.EvalResult, error) {
	f.answer(ctx)
	return nodeproto.EvalResult{}, nil
}

func TestCodeNameAnswersInBodiesAndCallbacks(t *testing.T) {
	const outside = "error: CodeName is only available inside a job or step body or callback"
	for field, want := range map[string]string{
		`,"code_name":"stored-name"`:           "stored-name",
		`,"code_name_unknown":"stored reason"`: "error: stored reason",
		``:                                     "error: this engine does not report a code name",
		`,"code_name":"stored-name","code_name_unknown":"stored reason"`: "stored-name",
	} {
		synctest.Test(t, func(t *testing.T) {
			hello := strings.Replace(wireHello("h"), `"job_id":"j"`, `"job_id":"j"`+field, 1)
			input, write := io.Pipe()
			var output bytes.Buffer
			operations := &codeOperations{answers: make(chan string, 3)}
			done := make(chan error, 1)
			go func() { done <- Serve(context.Background(), input, &output, Config{Operations: operations}) }()
			send := func(line string) string {
				if _, err := io.WriteString(write, line+"\n"); err != nil {
					t.Error(err)
				}
				return <-operations.answers
			}
			if _, err := io.WriteString(write, hello+"\n"); err != nil {
				t.Fatal(err)
			}
			if got := send(wirePlan("p")); got != outside {
				t.Errorf("plan read %q", got)
			}
			if got := send(`{"id":"s","op":"run_step","job":"j","step":"a","attempt":1,"settled":[]}`); got != want {
				t.Errorf("step read %q, want %q", got, want)
			}
			if got := send(`{"id":"e","op":"eval","closure":"c"}`); got != want {
				t.Errorf("eval read %q, want %q", got, want)
			}
			if err := write.Close(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
