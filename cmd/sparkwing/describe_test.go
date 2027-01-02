//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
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

// describingSource writes a standard-library pipeline module that answers a
// description with the given pipeline list.
func describingSource(t *testing.T, sparkwingDir string, pipelines []nodewire.PipelineDescription) {
	t.Helper()
	raw, err := json.Marshal(pipelines)
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, filepath.Join(sparkwingDir, "main.go"), `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	in := bufio.NewScanner(os.NewFile(3, "requests"))
	out := os.NewFile(4, "replies")
	for in.Scan() {
		var req struct{ ID, Op string }
		if err := json.Unmarshal(in.Bytes(), &req); err != nil {
			os.Exit(9)
		}
		result := `+"`"+`{"protocol":2,"sdk":{"language":"go","version":"fixture"}}`+"`"+`
		if req.Op == "describe" {
			result = `+strconv.Quote(`{"pipelines":`+string(raw)+`}`)+`
		}
		fmt.Fprintf(out, "{\"reply\":%q,\"ok\":true,\"result\":%s}\n", req.ID, result)
	}
}
`)
}

func TestDescribeSeparatesExecutionGrammarFromPublicMetadata(t *testing.T) {
	t.Setenv("SPARKWING_HOME", t.TempDir())
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	writeRepoFile(t, filepath.Join(sparkwingDir, "go.mod"), "module fixture\n\ngo 1.26\n\nrequire github.com/sparkwing-dev/sparkwing/sparkwing v1.2.3\n")
	fixture, counter := filepath.Join(t.TempDir(), "pipeline"), filepath.Join(t.TempDir(), "starts")
	protocolFixture(t, fixture, counter, `[{"name":"deploy","args":[{"name":"token","type":"string","required":false,"secret":true,"default":"deploy"},{"name":"other","type":"string","required":false,"secret":true,"default":"bool"},{"name":"enabled","type":"bool","required":false}]}]`)
	gate, err := describeEntry(t.Context(), sparkwingDir, pipelineentry.Binary(fixture))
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
	printPipelineHelp(&help, public[0])
	if strings.Contains(help.String(), "deploy") || strings.Contains(help.String(), "bool") {
		t.Fatalf("private declarations entered help: %s", &help)
	}
}

func TestIncompleteDiscoveryWithholdsUnknownNamesAndRoutingHints(t *testing.T) {
	t.Setenv("SPARKWING_HOME", t.TempDir())
	sparkwingDir := filepath.Join(t.TempDir(), ".sparkwing")
	fixture, counter := filepath.Join(t.TempDir(), "pipeline"), filepath.Join(t.TempDir(), "starts")
	protocolFixture(t, fixture, counter, `[{"name":"unknown-private-name","short":"unknown-private-short","args":[{"name":"unknown-private-arg","short":"unknown-private-alias","type":"string","required":false,"job_id":"unknown-private-job"}]},{"name":"broken","args":[],"error":{"code":"plan_failed","message":"unknown-private-error"}}]`)
	gate, err := describeEntry(t.Context(), sparkwingDir, pipelineentry.Binary(fixture))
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
	projectAt(t, "pipelines:\n  - name: demo\n    entrypoint: Demo\n")
	dir, err := findSparkwingDir()
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, filepath.Join(dir, "go.mod"), "module completionfixture\n\ngo 1.26\n")
	for _, tc := range []struct{ name, value, want string }{
		{"accent straddles", strings.Repeat("a", 78) + "é-tail", strings.Repeat("a", 77) + "..."},
		{"emoji straddles", strings.Repeat("a", 78) + "😀-tail", strings.Repeat("a", 77) + "..."},
		{"accent fits", strings.Repeat("a", 75) + "é-tail", strings.Repeat("a", 75) + "é..."},
		{"controls", "hello \x1b]52;c;clipboard\a\x1b[2J", `"hello \x1b]52;c;clipboard\a\x1b[2J"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			describingSource(t, dir, []nodewire.PipelineDescription{{Name: "Demo", Short: tc.value, Args: []nodewire.ArgumentDescription{}}})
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

func TestPipelineAliasFlagsUseRegisteredName(t *testing.T) {
	dir, registered := aliasProject(t)
	describingSource(t, dir, []nodewire.PipelineDescription{registered})
	flags, err := pipelineFlags(t.Context(), dir, "deploy-prod")
	if err != nil || !reflect.DeepEqual(flags, registered.Args) {
		t.Fatalf("alias flags: %+v %v", flags, err)
	}
}

func TestPipelineAliasDoesNotFallBackToAnUnrelatedRegistration(t *testing.T) {
	dir, registered := aliasProject(t)
	registered.Name = "deploy-prod"
	describingSource(t, dir, []nodewire.PipelineDescription{registered})
	if _, err := boundPipelineSchema([]nodewire.PipelineDescription{registered}, clisurface.PipelineIdentity{Name: "deploy-prod", Entrypoint: "Deploy"}); err == nil || !strings.Contains(err.Error(), "deploy-prod") {
		t.Fatalf("missing registration used the Go type name: %v", err)
	}
	if _, err := pipelineFlags(t.Context(), dir, "deploy-prod"); err == nil {
		t.Fatal("completion used an unrelated registration")
	}
}
