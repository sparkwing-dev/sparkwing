//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
