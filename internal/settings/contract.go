// Package settings owns precedence so hosts consume sealed settings instead of
// re-reading their own environment or machine files after a run is admitted.
package settings

import (
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// Source preserves the origin needed to explain a refusal without leaking values.
type Source string

const (
	Flag            Source = "flag"
	Env             Source = "env"
	sourceRun       Source = "run"
	projectPipeline Source = "project.pipeline"
	projectDefaults Source = "project.defaults"
	code            Source = "code"
	machine         Source = "machine"
	Default         Source = "default"
	teamDB          Source = "operator.team"
	GlobalDB        Source = "operator.global"
)

// Origin keeps source, file, key and line when a value moves into the sealed run spec.
type Origin struct {
	Source Source `json:"source"`
	File   string `json:"file,omitempty"`
	Key    string `json:"key"`
	Line   int    `json:"line,omitempty"`
}

// rule is the precedence-document and conformance-test source for one setting.
type rule struct {
	Key     string
	Sources []Source
}

// Values supplies the settings resolved by this package.
type Values struct {
	runspec.Options
	Args    map[string]string
	Guards  *projectconfig.Guards
	Origins map[string]Origin
}

// Context carries facts used for defaults without reading process-global state.
type Context struct {
	Origin    runspec.Origin
	Hook      runspec.Hook
	Submitter bool
	Local     bool
	Detached  bool
	NumCPU    int
	Terminal  bool
}

// Inputs has a fixed field for each source, rather than caller-ordered layers.
// Non-submitters require the sealed projection and never consult local preferences
// for accepted settings. Machine and env values are captured at intake once.
type Inputs struct {
	ceilings    runspec.Ceilings
	Flags       Values
	Environment Values
	Sealed      Values
	Pipeline    Values
	Defaults    Values
	Code        Values
	Machine     Values
	Context     Context
}

// Error names invalid or conflicting input without echoing secrets. Above-ceiling
// errors carry both nonsecret values and origins; ambiguous profiles fail closed.
type Error struct {
	Key         string
	From        Origin
	CeilingFrom *Origin
	Value       string
	Ceiling     string
	Reason      string
}

// PlanInputs permits only captured request inputs and checkout-derived declarations.
// Context supplies trusted execution facts, never machine or environment preferences.
// Request and its ceilings are loaded from server-owned intake state; Declarations is the
// submitted restricted checkout projection, never unrestricted Values or premerged winners.
type PlanInputs struct {
	Request      runspec.SealedRequest
	Declarations runspec.CheckoutDeclarations
	Plan         nodewire.PlanDoc
	Context      Context
}

// ExpansionInputs prevents generated jobs from consulting new host preferences.
type ExpansionInputs struct {
	Spec    runspec.Spec
	Plan    nodewire.PlanDoc
	Context Context
}

// safety: every layer the store or a client stamps on a sealed setting needs an entry,
// or plan resolution refuses the run.
var originLayers = map[Source]runspec.Layer{
	Flag: runspec.LayerFlag, Env: runspec.LayerEnv, sourceRun: runspec.LayerSealed,
	projectPipeline: runspec.LayerProjectPipeline, projectDefaults: runspec.LayerProjectDefaults,
	code: runspec.LayerCode, machine: runspec.LayerMachine, Default: runspec.LayerDefault,
	teamDB: runspec.LayerOperatorTeam, GlobalDB: runspec.LayerOperatorGlobal,
}
