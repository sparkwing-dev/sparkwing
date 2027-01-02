//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func protocolFixture(t *testing.T, path, counter, pipelines string) {
	t.Helper()
	writeExec(t, path, `#!/bin/sh
echo x >> `+counter+`
while read -r line <&3; do
 id=$(printf '%s' "$line" | sed 's/.*"id":"\([^"]*\)".*/\1/')
 case "$line" in
 *'"op":"hello"'*) payload='"ok":true,"result":{"protocol":2,"sdk":{"language":"go","version":"fixture"}}}' ;;
 *'"op":"describe"'*) payload='"ok":true,"result":{"pipelines":`+pipelines+`}}' ;;
 *) exit 9 ;;
 esac
 printf '{"reply":"%s",%s\n' "$id" "$payload" >&4
done
`)
}

func starts(t *testing.T, counter string) int {
	t.Helper()
	raw, err := os.ReadFile(counter)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "x")
}

func declared(t *testing.T, pipelines string) nodewire.DescribeDoc {
	t.Helper()
	var doc nodewire.DescribeDoc
	if err := json.Unmarshal([]byte(`{"pipelines":`+pipelines+`}`), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestDescribeSeparatesExecutionGrammarFromPublicMetadata(t *testing.T) {
	gate, err := runspec.NewDeclarationGate(declared(t, `[{"name":"deploy","args":[{"name":"token","type":"string","required":false,"secret":true,"default":"deploy"},{"name":"other","type":"string","required":false,"secret":true,"default":"bool"},{"name":"enabled","type":"bool","required":false}]}]`), secrets.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := findPipelineSchema(gate.Declarations().Pipelines, "deploy")
	if err != nil {
		t.Fatal(err)
	}
	args, err := parsePipelineArgs(schema, []string{"--enabled"})
	if err != nil || args["enabled"] != "true" {
		t.Fatalf("redaction changed argument grammar: %v %v", args, err)
	}
	public := gate.Presentation().Pipelines
	if len(public) != 1 || public[0].Name != "***" || public[0].Args[2].Type != "***" {
		t.Fatalf("private routing metadata entered the public presentation: %+v", public)
	}
	var help bytes.Buffer
	printPipelineHelp(&help, public[0], &acceptedFlags{Run: 1}, "")
	if strings.Contains(help.String(), "deploy") || strings.Contains(help.String(), "bool") {
		t.Fatalf("private declarations entered help: %s", &help)
	}
}

func TestIncompleteDiscoveryWithholdsUnknownNamesAndRoutingHints(t *testing.T) {
	gate, err := runspec.NewDeclarationGate(declared(t, `[{"name":"unknown-private-name","short":"unknown-private-short","args":[{"name":"unknown-private-arg","short":"unknown-private-alias","type":"string","required":false,"job_id":"unknown-private-job"}]},{"name":"broken","args":[],"error":{"code":"plan_failed","message":"unknown-private-error"}}]`), secrets.NewMasker())
	if gate == nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(gate.Presentation())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "unknown-private") || strings.Contains(string(raw), "broken") {
		t.Fatalf("unclassified presentation is public: %s", raw)
	}
	if !strings.Contains(string(raw), "details withheld") {
		t.Fatalf("incomplete presentation lacks explanation: %s", raw)
	}
}

func TestCompletionHintRuneBoundary(t *testing.T) {
	t.Setenv("SPARKWING_HOME", t.TempDir())
	for _, tc := range []struct{ name, value, want string }{
		{"accent straddles", strings.Repeat("a", 78) + "é-tail", strings.Repeat("a", 77) + "..."},
		{"emoji straddles", strings.Repeat("a", 78) + "😀-tail", strings.Repeat("a", 77) + "..."},
		{"accent fits", strings.Repeat("a", 75) + "é-tail", strings.Repeat("a", 75) + "é..."},
		{"controls", "hello \x1b]52;c;clipboard\a\x1b[2J", `"hello \x1b]52;c;clipboard\a\x1b[2J"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			description, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			projectAt(t, "pipelines:\n  - name: demo\n    entrypoint: Demo\n    description: "+string(description)+"\n")
			var out strings.Builder
			if err := runInternalCompletePipelines(&out, nil); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), "demo\t"+tc.want+"\n"; got != want || !utf8.ValidString(got) {
				t.Fatalf("completion=%q want=%q", got, want)
			}
		})
	}
}

func TestPipelineAliasDoesNotFallBackToAnUnrelatedRegistration(t *testing.T) {
	_, registered := aliasProject(t)
	registered.Name = "deploy-prod"
	if _, err := boundPipelineSchema([]nodewire.PipelineDescription{registered}, clisurface.PipelineIdentity{Name: "deploy-prod", Entrypoint: "Deploy"}); err == nil || !strings.Contains(err.Error(), "deploy-prod") {
		t.Fatalf("missing registration used the Go type name: %v", err)
	}
}
