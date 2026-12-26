package sparkwing

import (
	"context"
	"time"
)

type resolvedPipelineRef struct {
	RunID string
	Data  []byte
}

type pipelineResolver interface {
	resolve(ctx context.Context, pipeline, nodeID string, maxAge time.Duration, fromAnyRun, fromProvenRun bool) (*resolvedPipelineRef, error)
}

func pipelineResolverFromContext(ctx context.Context) pipelineResolver {
	if r, ok := ctx.Value(keyPipelineResolver).(pipelineResolver); ok {
		return r
	}
	return nil
}

type pipelineResolverFunc func(ctx context.Context, pipeline, nodeID string, maxAge time.Duration, fromAnyRun, fromProvenRun bool) (*resolvedPipelineRef, error)

func (f pipelineResolverFunc) resolve(ctx context.Context, pipeline, nodeID string, maxAge time.Duration, fromAnyRun, fromProvenRun bool) (*resolvedPipelineRef, error) {
	return f(ctx, pipeline, nodeID, maxAge, fromAnyRun, fromProvenRun)
}
