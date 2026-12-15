package runspec

import (
	"encoding/json"
	"strings"
	"testing"
)

func localHostRequest() Request {
	sha := strings.Repeat("a", 40)
	return Request{Version: 1, Team: "team", Pipeline: "gate", Mode: IntakeExecute, Dispatch: DispatchHost, Origin: OriginLocal, Git: Git{Repository: Repository{Key: "gh:42"}, SHA: sha}, Source: Source{Ref: sha}}
}

func TestHookContextSealsOnlyForLocalHostExecution(t *testing.T) {
	plain, err := SealRequest(localHostRequest(), IntakeFacts{RunID: "run"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	// safety: runs sealed before hook context existed must keep their canonical bytes and hash.
	if strings.Contains(string(raw), `"hook"`) {
		t.Fatalf("request without hook context encodes it: %s", raw)
	}
	for _, hook := range []Hook{HookPreCommit, HookPrePush, HookPostCommit} {
		request := localHostRequest()
		request.Hook = hook
		sealed, err := SealRequest(request, IntakeFacts{RunID: "run"})
		if err != nil {
			t.Fatalf("%s: %v", hook, err)
		}
		if sealed.Request.Hook != hook || sealed.Hash == plain.Hash {
			t.Fatalf("%s: hook context is not part of the sealed request", hook)
		}
	}
	for name, mutate := range map[string]func(*Request){
		"unmanaged hook":      func(r *Request) { r.Hook = "commit-msg" },
		"trigger origin":      func(r *Request) { r.Hook, r.Origin = HookPreCommit, OriginTrigger },
		"child origin":        func(r *Request) { r.Hook, r.Origin = HookPreCommit, OriginChild },
		"publication":         func(r *Request) { r.Hook, r.Mode = HookPreCommit, IntakePublish },
		"controller dispatch": func(r *Request) { r.Hook, r.Dispatch = HookPreCommit, DispatchController },
	} {
		request := localHostRequest()
		mutate(&request)
		if _, err := SealRequest(request, IntakeFacts{RunID: "run"}); err == nil || !strings.Contains(err.Error(), "hook") {
			t.Errorf("%s: sealed hook context: %v", name, err)
		}
	}
}
