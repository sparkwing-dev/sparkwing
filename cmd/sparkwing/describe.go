package main

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// perf: each run read is a full run detail, so flagRunsRead bounds one Tab press.
const flagRunsRead = 5

// safety: flagReadTimeout bounds help and completion when the controller is starting or hung.
const flagReadTimeout = 2 * time.Second

type acceptedFlags struct {
	Flags      []nodewire.ArgumentDescription
	Run        int64
	Repository string
}

// safety: lastAcceptedFlags connects only to a controller that is already running.
func lastAcceptedFlags(ctx context.Context, pipelineName string) (found *acceptedFlags, err error) {
	ctx, cancel := context.WithTimeout(ctx, flagReadTimeout)
	defer cancel()
	reader, closeTransport, err := resolveRunReader(ctx, "", runningControllerOptions)
	if err != nil {
		return nil, err
	}
	defer closeTransport()
	page, err := reader.ListRuns(ctx, controllerwire.RunQuery{Pipeline: pipelineName, Limit: flagRunsRead})
	if err != nil {
		return nil, err
	}
	for _, run := range page.Runs {
		if run.SealedAt != nil {
			return &acceptedFlags{Flags: run.ArgumentDeclarations, Run: run.Number, Repository: run.Inputs.Git.Repository.Display}, nil
		}
	}
	return nil, nil
}
