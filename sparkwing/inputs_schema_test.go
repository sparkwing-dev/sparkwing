package sparkwing

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type allTypesInputs struct {
	S    string            `flag:"s"`
	B    bool              `flag:"b"`
	I    int               `flag:"i"`
	I64  int64             `flag:"i64"`
	F    float64           `flag:"f"`
	D    time.Duration     `flag:"d"`
	Strs []string          `flag:"strs"`
	Bag  map[string]string `flag:",extra"`
}

func TestParseInputsSchema_AllTypes(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(allTypesInputs{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !schema.Extra {
		t.Errorf("Extra should be true (bag field present)")
	}
	want := map[string]string{
		"s":    "string",
		"b":    "bool",
		"i":    "int",
		"i64":  "int64",
		"f":    "float64",
		"d":    "duration",
		"strs": "[]string",
	}
	got := map[string]string{}
	for _, f := range schema.Fields {
		if f.isExtraBag {
			continue
		}
		got[f.Name] = f.Type
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("type mapping mismatch:\nwant %v\ngot  %v", want, got)
	}
}

type extraWithOtherTags struct {
	X map[string]string `flag:",extra" desc:"forbidden"`
}

func TestParseInputsSchema_ExtraCantCombineWithOtherTags(t *testing.T) {
	_, err := parseInputsSchema(reflect.TypeOf(extraWithOtherTags{}))
	if err == nil || !strings.Contains(err.Error(), "cannot combine") {
		t.Fatalf("expected extra+other-tags error, got %v", err)
	}
}

type extraNotAMap struct {
	X string `flag:",extra"`
}

func TestParseInputsSchema_ExtraNeedsMapType(t *testing.T) {
	_, err := parseInputsSchema(reflect.TypeOf(extraNotAMap{}))
	if err == nil || !strings.Contains(err.Error(), "map[string]string") {
		t.Fatalf("expected extra-needs-map error, got %v", err)
	}
}

type doubleExtra struct {
	A map[string]string `flag:",extra"`
	B map[string]string `flag:",extra"`
}

func TestParseInputsSchema_AtMostOneExtra(t *testing.T) {
	_, err := parseInputsSchema(reflect.TypeOf(doubleExtra{}))
	if err == nil || !strings.Contains(err.Error(), "at most one") {
		t.Fatalf("expected double-extra error, got %v", err)
	}
}

type duplicateName struct {
	A string `flag:"x"`
	B string `flag:"x"`
}

type unsupportedFieldType struct {
	X complex64 `flag:"x"`
}

func TestParseInputsSchema_UnsupportedTypeRejected(t *testing.T) {
	_, err := parseInputsSchema(reflect.TypeOf(unsupportedFieldType{}))
	if err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("expected unsupported-type error, got %v", err)
	}
}

type mapNotExtra struct {
	X map[string]string `flag:"x"`
}

func TestParseInputsSchema_MapWithoutExtraRejected(t *testing.T) {
	_, err := parseInputsSchema(reflect.TypeOf(mapNotExtra{}))
	if err == nil || !strings.Contains(err.Error(), "supported with flag:\",extra\"") {
		t.Fatalf("expected map-needs-extra error, got %v", err)
	}
}

type withUntaggedField struct {
	Tagged string `flag:"x"`
	//lint:ignore U1000 exists to exercise the untagged-field skip path
	internal int //nolint:unused // paired with the lint:ignore U1000 above; both target this field
}

func TestParseInputsSchema_SkipsUntagged(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(withUntaggedField{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(schema.Fields) != 1 {
		t.Fatalf("expected 1 field (untagged skipped), got %d", len(schema.Fields))
	}
	if schema.Fields[0].Name != "x" {
		t.Errorf("got field %q, want x", schema.Fields[0].Name)
	}
}

type populateAllInputs struct {
	S    string            `flag:"s"`
	B    bool              `flag:"b"`
	I    int               `flag:"i"`
	I64  int64             `flag:"i64"`
	F    float64           `flag:"f"`
	D    time.Duration     `flag:"d"`
	Strs []string          `flag:"strs"`
	Bag  map[string]string `flag:",extra"`
}

func TestPopulateInputs_AllTypes(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(populateAllInputs{}))
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	var in populateAllInputs
	err = populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{
		"s":       "hello",
		"b":       "true",
		"i":       "42",
		"i64":     "9999999999",
		"f":       "3.14",
		"d":       "1h30m",
		"strs":    "a,b,c",
		"unknown": "stashed",
	})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if in.S != "hello" {
		t.Errorf("S=%q", in.S)
	}
	if !in.B {
		t.Errorf("B=false")
	}
	if in.I != 42 {
		t.Errorf("I=%d", in.I)
	}
	if in.I64 != 9_999_999_999 {
		t.Errorf("I64=%d", in.I64)
	}
	if in.F != 3.14 {
		t.Errorf("F=%v", in.F)
	}
	if in.D != 90*time.Minute {
		t.Errorf("D=%v", in.D)
	}
	if !reflect.DeepEqual(in.Strs, []string{"a", "b", "c"}) {
		t.Errorf("Strs=%v", in.Strs)
	}
	if in.Bag["unknown"] != "stashed" {
		t.Errorf("Bag missing unknown: %v", in.Bag)
	}
}

func TestPopulateInputs_BagFieldAcceptsUnknown(t *testing.T) {
	type bagged struct {
		X     string            `flag:"x"`
		Extra map[string]string `flag:",extra"`
	}
	schema, _ := parseInputsSchema(reflect.TypeOf(bagged{}))
	var in bagged
	err := populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{
		"x":   "primary",
		"foo": "1",
		"bar": "2",
	})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if in.X != "primary" {
		t.Errorf("X=%q", in.X)
	}
	if in.Extra["foo"] != "1" || in.Extra["bar"] != "2" {
		t.Errorf("Extra missing entries: %v", in.Extra)
	}
	if _, present := in.Extra["x"]; present {
		t.Errorf("declared flag %q should not appear in the bag: %v", "x", in.Extra)
	}
}

func TestPopulateInputs_BadIntErrors(t *testing.T) {
	type intInputs struct {
		Count int `flag:"count"`
	}
	schema, _ := parseInputsSchema(reflect.TypeOf(intInputs{}))
	var in intInputs
	err := populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{"count": "abc"})
	if err == nil || !strings.Contains(err.Error(), "invalid int") {
		t.Fatalf("expected invalid-int error, got %v", err)
	}
}

func TestPopulateInputs_BadDurationErrors(t *testing.T) {
	type d struct {
		T time.Duration `flag:"t"`
	}
	schema, _ := parseInputsSchema(reflect.TypeOf(d{}))
	var in d
	err := populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{"t": "30 days"})
	if err == nil || !strings.Contains(err.Error(), "invalid duration") {
		t.Fatalf("expected invalid-duration error, got %v", err)
	}
}

type roundTripInputs struct {
	S    string            `flag:"s"`
	B    bool              `flag:"b"`
	I    int               `flag:"i"`
	D    time.Duration     `flag:"d"`
	Strs []string          `flag:"strs"`
	Bag  map[string]string `flag:",extra"`
}

func TestFlattenInputs_RoundTrip(t *testing.T) {
	original := roundTripInputs{
		S:    "hello",
		B:    true,
		I:    7,
		D:    2 * time.Hour,
		Strs: []string{"x", "y"},
		Bag:  map[string]string{"extra": "val"},
	}
	flat, err := flattenInputs(original)
	if err != nil {
		t.Fatalf("flatten: %v", err)
	}
	schema, _ := parseInputsSchema(reflect.TypeOf(roundTripInputs{}))
	var back roundTripInputs
	if err := populateInputs(schema, reflect.ValueOf(&back).Elem(), flat); err != nil {
		t.Fatalf("repopulate: %v", err)
	}
	if back.S != original.S || back.B != original.B || back.I != original.I || back.D != original.D {
		t.Errorf("scalar round-trip mismatch: original=%+v back=%+v", original, back)
	}
	if !reflect.DeepEqual(back.Strs, original.Strs) {
		t.Errorf("slice round-trip mismatch: original=%v back=%v", original.Strs, back.Strs)
	}
	if back.Bag["extra"] != "val" {
		t.Errorf("bag round-trip lost entry: %v", back.Bag)
	}
}

type secretInputs struct {
	Token string `flag:"token" secret:"true"`
}

type secretPipe struct{ captured secretInputs }

func (sp *secretPipe) Plan(_ context.Context, plan *Plan, in secretInputs, rc RunContext) error {
	sp.captured = in
	Job(plan, rc.Pipeline, func(ctx context.Context) error { return nil })
	return nil
}

type secretValuesCreds struct {
	Token   string `flag:"token" secret:"true"`
	Backup  string `flag:"backup" secret:"true" default:"fallback-secret"`
	Visible string `flag:"visible"`
	Empty   string `flag:"empty" secret:"true"`
}

type secretValuesPipe struct{}

func (secretValuesPipe) Plan(_ context.Context, _ *Plan, _ secretValuesCreds, _ RunContext) error {
	return errors.New("from-args fallback-secret not-secret")
}

func TestStandaloneSDKReturnsAuthorPlanningError(t *testing.T) {
	isolateRegistry(t)
	name := "secret-values-fixture"
	Register[secretValuesCreds](name, func() Pipeline[secretValuesCreds] {
		return secretValuesPipe{}
	})
	_, _, err := (sdkOperations{}).Plan(t.Context(), name, map[string]string{
		"token":   "from-args",
		"visible": "not-secret",
	}, nodeproto.RunContext{})
	if err == nil || err.Error() != "from-args fallback-secret not-secret" {
		t.Fatalf("planning diagnostic = %v", err)
	}
}

func TestRegister_SchemaCarriesSecretBit(t *testing.T) {
	isolateRegistry(t)
	captured := &secretPipe{}
	name := "secret-bit-fixture"
	Register[secretInputs](name, func() Pipeline[secretInputs] { return captured })
	reg, ok := lookup(name)
	if !ok {
		t.Fatal("not registered")
	}
	if len(reg.Schema.Fields) != 1 {
		t.Fatalf("schema fields=%d", len(reg.Schema.Fields))
	}
	if !reg.Schema.Fields[0].Secret {
		t.Errorf("secret bit lost in schema: %+v", reg.Schema.Fields[0])
	}
}

type embeddedSkipFilter struct {
	Skip string `flag:"skip" desc:"comma-separated job names to skip"`
	Only string `flag:"only" desc:"comma-separated job names to run exclusively"`
}

type embedOuter struct {
	Version string `flag:"version" desc:"release tag"`
	embeddedSkipFilter
}

func TestParseInputsSchema_RecursesAnonymousEmbed(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(embedOuter{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := map[string]string{}
	for _, f := range schema.Fields {
		got[f.Name] = f.Type
	}
	want := map[string]string{
		"version": "string",
		"skip":    "string",
		"only":    "string",
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("embedded flags missing:\nwant %v\ngot  %v", want, got)
	}
}

func TestPopulateInputs_AnonymousEmbed(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(embedOuter{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var in embedOuter
	err = populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{
		"version": "v1.2.3",
		"skip":    "lint",
		"only":    "build",
	})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if in.Version != "v1.2.3" {
		t.Errorf("Version=%q", in.Version)
	}
	if in.Skip != "lint" {
		t.Errorf("Skip=%q", in.Skip)
	}
	if in.Only != "build" {
		t.Errorf("Only=%q", in.Only)
	}
}

func TestFlattenInputs_AnonymousEmbedRoundTrip(t *testing.T) {
	in := embedOuter{
		Version: "v9",
		embeddedSkipFilter: embeddedSkipFilter{
			Skip: "a,b",
			Only: "c",
		},
	}
	flat, err := flattenInputs(in)
	if err != nil {
		t.Fatalf("flatten: %v", err)
	}
	if flat["version"] != "v9" || flat["skip"] != "a,b" || flat["only"] != "c" {
		t.Errorf("flattened embed lost values: %v", flat)
	}
	schema, _ := parseInputsSchema(reflect.TypeOf(embedOuter{}))
	var back embedOuter
	if err := populateInputs(schema, reflect.ValueOf(&back).Elem(), flat); err != nil {
		t.Fatalf("repopulate: %v", err)
	}
	if back != in {
		t.Errorf("round-trip mismatch: in=%+v back=%+v", in, back)
	}
}

type EmbeddedSkipFilter struct {
	Skip string `flag:"skip" desc:"comma-separated job names to skip"`
	Only string `flag:"only" desc:"comma-separated job names to run exclusively"`
}

type embedOuterPtr struct {
	Version string `flag:"version"`
	*EmbeddedSkipFilter
}

func TestPopulateInputs_AnonymousPointerEmbedAllocates(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(embedOuterPtr{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var in embedOuterPtr
	err = populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{
		"version": "v1",
		"skip":    "x",
	})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if in.EmbeddedSkipFilter == nil {
		t.Fatal("pointer embed not allocated")
	}
	if in.Skip != "x" {
		t.Errorf("Skip=%q via pointer embed", in.Skip)
	}
}

type embedShadowed struct {
	Version string `flag:"version" desc:"outer wins"`
	embeddedVersion
}

type embeddedVersion struct {
	Version string `flag:"version" desc:"inner is shadowed"`
	Skip    string `flag:"skip"`
}

func TestParseInputsSchema_OuterShadowsEmbeddedFlag(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(embedShadowed{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(schema.Fields) != 2 {
		t.Fatalf("want 2 fields (version outer + skip), got %d: %+v", len(schema.Fields), schema.Fields)
	}
	for _, f := range schema.Fields {
		if f.Name == "version" && f.Description != "outer wins" {
			t.Errorf("inner version shadowed outer: desc=%q", f.Description)
		}
	}
}

type level3 struct {
	Deep string `flag:"deep"`
}
type level2 struct {
	level3
	Mid string `flag:"mid"`
}
type level1 struct {
	level2
	Top string `flag:"top"`
}

func TestParseInputsSchema_NestedEmbedTransitive(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(level1{}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := map[string]bool{}
	for _, f := range schema.Fields {
		got[f.Name] = true
	}
	for _, want := range []string{"top", "mid", "deep"} {
		if !got[want] {
			t.Errorf("nested embed missing flag %q (got %v)", want, got)
		}
	}
}

type embeddedRegPipe struct{ captured embedOuter }

func (p *embeddedRegPipe) Plan(_ context.Context, plan *Plan, in embedOuter, rc RunContext) error {
	p.captured = in
	Job(plan, rc.Pipeline, func(ctx context.Context) error { return nil })
	return nil
}

func TestRegister_EmbeddedArgsAppearInSchema(t *testing.T) {
	isolateRegistry(t)
	captured := &embeddedRegPipe{}
	name := "embedded-args-fixture"
	Register[embedOuter](name, func() Pipeline[embedOuter] { return captured })
	reg, ok := lookup(name)
	if !ok {
		t.Fatal("not registered")
	}
	if len(reg.Schema.Fields) != 3 {
		t.Fatalf("want 3 schema fields (version, skip, only), got %d: %+v", len(reg.Schema.Fields), reg.Schema.Fields)
	}
}

type embedFirst struct {
	embeddedSkipFilter
	Skip bool `flag:"skip" desc:"outer"`
}

func TestParseInputsSchema_OuterFlagReplacesAnEarlierEmbeddedOne(t *testing.T) {
	schema, err := parseInputsSchema(reflect.TypeOf(embedFirst{}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range schema.Fields {
		got = append(got, f.Name+" "+f.Type)
	}
	if want := []string{"skip bool", "only string"}; !reflect.DeepEqual(want, got) {
		t.Fatalf("fields = %q, want %q", got, want)
	}
	var in embedFirst
	if err := populateInputs(schema, reflect.ValueOf(&in).Elem(), map[string]string{"skip": "true"}); err != nil || !in.Skip || in.embeddedSkipFilter.Skip != "" {
		t.Fatalf("populate = %+v, %v; want only the outer field filled", in, err)
	}
}

func TestDescribe_OneFlagOnTwoOuterFieldsLeavesOtherPipelinesUsable(t *testing.T) {
	type twice struct {
		First  string `flag:"target" desc:"first"`
		Second string `flag:"target" desc:"second"`
	}
	isolateRegistry(t)
	Register[NoInputs]("healthy", func() Pipeline[NoInputs] {
		return protocolDiscoveryPipeline[NoInputs]{declare: func(*Plan, NoInputs) error { return nil }}
	})
	Register[twice]("repeated", func() Pipeline[twice] {
		return protocolDiscoveryPipeline[twice]{declare: func(*Plan, twice) error { return nil }}
	})
	doc, err := (sdkOperations{}).Describe(t.Context())
	want := nodeproto.DescribeDoc{Pipelines: []nodeproto.PipelineDescription{
		{Name: "healthy", Args: []nodeproto.ArgumentDescription{}},
		{Name: "repeated", Args: []nodeproto.ArgumentDescription{
			{Name: "target", Type: "string", Description: "first"},
			{Name: "target", Type: "string", Description: "second"},
		}},
	}}
	if err != nil || !reflect.DeepEqual(doc, want) {
		t.Fatalf("describe = %+v, %v; want both fields listed for the host to refuse: %+v", doc, err, want)
	}
}
