package controller_test

import (
	"strings"
	"testing"
)

const pushPathsConfig = `pipelines:
  - name: deploy
    entrypoint: Deploy
    on:
      push:
        branches: [main]
        paths: [src/*]
`

func pushTouching(sha string, files ...string) map[string]any {
	payload := pushPayload(7, 701, "acme/widgets", sha)
	payload["before"] = headSHA
	payload["commits"] = []any{map[string]any{"id": sha, "added": []any{}, "removed": []any{}, "modified": files}}
	return payload
}

func TestPushPathsDecideWhichAutomationPushesStartARun(t *testing.T) {
	f := newAppFixture(t)
	owner := f.ghUser(501, "olga")
	f.connect(owner, 501, 7, acmeAdmin)
	f.app.SetCommit("acme/widgets", "main", headSHA)
	f.app.SetFile("acme/widgets", headSHA, ".sparkwing/sparkwing.yaml", []byte(pushPathsConfig))
	if out := automationPreview(t, f, owner); out["status"] != "ready" {
		t.Fatalf("discovery of a pipeline declaring on.push.paths = %+v, want status ready", out)
	}
	enableAutomation(t, f, owner)

	if _, out := f.deliver("push", pushTouching(strings.Repeat("2", 40), "docs/readme.md"), ""); out["status"] != "ignored" {
		t.Errorf("push touching only docs/readme.md = %+v, want status ignored", out)
	}
	if _, out := f.deliver("push", pushTouching(strings.Repeat("3", 40), "src/main.go"), ""); out["status"] != "dispatched" {
		t.Errorf("push touching src/main.go = %+v, want status dispatched", out)
	}
}

func TestPushPathsDecideWhichSubscribedPushesStartARun(t *testing.T) {
	f := newAppFixture(t)
	owner := f.ghUser(501, "olga")
	f.connect(owner, 501, 7, acmeAdmin)
	f.app.SetCommit("acme/widgets", "main", headSHA)
	f.app.SetFile("acme/widgets", headSHA, ".sparkwing/sparkwing.yaml", []byte(pushPathsConfig))
	if code := f.subscribe(owner, "acme/widgets", "deploy", nil); code/100 != 2 {
		t.Fatalf("subscribe = %d, want success", code)
	}

	if _, out := f.deliver("push", pushTouching(strings.Repeat("2", 40), "docs/readme.md"), ""); out["status"] != "ignored" {
		t.Errorf("push touching only docs/readme.md = %+v, want status ignored", out)
	}
	if _, out := f.deliver("push", pushTouching(strings.Repeat("3", 40), "src/main.go"), ""); out["status"] != "dispatched" {
		t.Errorf("push touching src/main.go = %+v, want status dispatched", out)
	}
}
