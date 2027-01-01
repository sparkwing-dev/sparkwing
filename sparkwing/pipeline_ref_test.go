package sparkwing

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type stubResolver struct {
	lastPipeline string
	lastNodeID   string
	lastMaxAge   time.Duration
	lastAnyRun   bool

	runID string
	data  []byte
	err   error
}

func (s *stubResolver) resolve(_ context.Context, pipeline, nodeID string, maxAge time.Duration, fromAnyRun bool) (*resolvedPipelineRef, error) {
	s.lastPipeline = pipeline
	s.lastNodeID = nodeID
	s.lastMaxAge = maxAge
	s.lastAnyRun = fromAnyRun
	if s.err != nil {
		return nil, s.err
	}
	return &resolvedPipelineRef{RunID: s.runID, Data: s.data}, nil
}

type buildOut struct {
	Digest string `json:"digest"`
	Tag    string `json:"tag"`
}

func TestRefToLastRun_Get_UnmarshalsData(t *testing.T) {
	payload, _ := json.Marshal(buildOut{Digest: "sha256:abc", Tag: "v1.2.3"})
	r := &stubResolver{runID: "run-xyz", data: payload}
	ctx := context.WithValue(context.Background(), keyPipelineResolver, r)

	ref := RefToLastRun[buildOut]("build", "artifact", MaxAge(1*time.Hour))
	got := ref.Get(ctx)

	if got.Digest != "sha256:abc" || got.Tag != "v1.2.3" {
		t.Fatalf("wrong output: %+v", got)
	}
	if r.lastPipeline != "build" || r.lastNodeID != "artifact" || r.lastMaxAge != time.Hour {
		t.Fatalf("resolver called with wrong args: %+v", r)
	}
}

func TestRefToLastRun_Get_PanicsWithoutResolver(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		msg, _ := r.(string)
		if !strings.Contains(msg, "pipeline resolver") {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	ref := RefToLastRun[buildOut]("build", "artifact")
	ref.Get(context.Background())
}

func TestRefToLastRun_Get_PanicsOnResolverError(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		msg, _ := r.(string)
		if !strings.Contains(msg, "no matching run") {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	r := &stubResolver{err: errors.New("no matching run")}
	ctx := context.WithValue(context.Background(), keyPipelineResolver, r)
	ref := RefToLastRun[buildOut]("build", "artifact")
	ref.Get(ctx)
}

func TestRefToLastRun_Get_MissingOutputFails(t *testing.T) {
	defer func() {
		failure := recover()
		message, _ := failure.(string)
		if !strings.Contains(message, "build/artifact") || !strings.Contains(message, ErrRefAbsent.Error()) {
			t.Fatalf("missing output panic = %v", failure)
		}
	}()
	r := &stubResolver{runID: "run-empty", data: nil}
	ctx := context.WithValue(context.Background(), keyPipelineResolver, r)
	ref := RefToLastRun[buildOut]("build", "artifact")
	ref.Get(ctx)
}

func TestRefToLastRun_NoOptions(t *testing.T) {
	ref := RefToLastRun[buildOut]("build", "artifact")
	if ref.MaxAge != 0 {
		t.Fatalf("MaxAge: %v", ref.MaxAge)
	}
	if ref.Pipeline != "build" || ref.JobID != "artifact" {
		t.Fatalf("fields: %+v", ref)
	}
}

func TestCollectRefs_DiscoversFilledRefFields(t *testing.T) {
	type JobNode struct {
		Build    Ref[buildOut]
		NotARef  string
		InRun    Ref[buildOut]
		Unfilled Ref[buildOut]
	}
	job := &JobNode{
		Build: RefToLastRun[buildOut]("build", "artifact", MaxAge(1*time.Hour)),
		InRun: Ref[buildOut]{JobID: "sibling"},
	}
	got := collectRefs(job)
	want := []refTarget{{Pipeline: "build", NodeID: "artifact"}, {NodeID: "sibling"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("collectRefs = %+v, want %+v", got, want)
	}
}

func TestPipelineResolverFunc_AdaptsPlainFunction(t *testing.T) {
	called := false
	fn := pipelineResolverFunc(func(_ context.Context, pipeline, nodeID string, maxAge time.Duration, fromAnyRun bool) (*resolvedPipelineRef, error) {
		called = true
		return &resolvedPipelineRef{RunID: "fn-run", Data: []byte(`{"digest":"z","tag":"z"}`)}, nil
	})
	ctx := context.WithValue(context.Background(), keyPipelineResolver, fn)
	got := RefToLastRun[buildOut]("x", "y").Get(ctx)
	if !called || got.Digest != "z" {
		t.Fatalf("func resolver not invoked properly: called=%v got=%+v", called, got)
	}
}

func TestRefToLastRunFromAnyRunIsDeclaredAndResolved(t *testing.T) {
	resolver := &stubResolver{data: []byte(`{"digest":"ok"}`)}
	ctx := context.WithValue(t.Context(), keyPipelineResolver, resolver)
	ref := RefToLastRun[buildOut]("build", "artifact", FromAnyRun())
	_ = ref.Get(ctx)
	plan := NewPlan()
	node := Job(plan, "consumer", &refConsumerJob{Prev: ref})
	declared := jobDocument(plan, node).References
	if len(declared) != 1 || !declared[0].FromAnyRun {
		t.Fatalf("sealed declaration lost opt-out: %+v", declared)
	}
	if !resolver.lastAnyRun || !ref.target().AnyRun {
		t.Fatal("opt-out was lost from the runtime or declared reference")
	}
	if RefToLastRun[buildOut]("build", "artifact").AnyRun {
		t.Fatal("reference defaults to any run")
	}
}

func TestRefFromProvenRunAtCommitRefusesTryGetAndDeclaresNoRead(t *testing.T) {
	ref := RefToLastRun[buildOut]("build", "artifact", FromProvenRunAtCommit())
	plan := NewPlan()
	node := Job(plan, "consumer", &refConsumerJob{Prev: ref})
	if declared := jobDocument(plan, node).References; len(declared) != 0 {
		t.Fatalf("a proven reference declared a read: %+v", declared)
	}
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "looking up a run proven at this commit is not available in this version") {
			t.Fatalf("TryGet on a proven reference said %q", msg)
		}
	}()
	ctx := context.WithValue(t.Context(), keyPipelineResolver, &stubResolver{data: []byte(`{}`)})
	ref.TryGet(ctx)
	t.Fatal("a proven reference read a run")
}

func TestRefFromProvenRunAtCommitRefusesToRead(t *testing.T) {
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "looking up a run proven at this commit is not available in this version") {
			t.Fatalf("reading a proven reference said %q", msg)
		}
	}()
	resolver := &stubResolver{data: []byte(`{}`)}
	ctx := context.WithValue(context.Background(), keyPipelineResolver, resolver)
	RefToLastRun[buildOut]("build", "artifact", FromProvenRunAtCommit()).Get(ctx)
	t.Fatal("a proven reference read a run")
}
