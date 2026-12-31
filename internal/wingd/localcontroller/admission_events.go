package localcontroller

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// RecordAdmissionEvent projects this controller's machine decisions into its run stream.
func (c *localController) RecordAdmissionEvent(ctx context.Context, holder, kind string, data map[string]any) error {
	run, node, ok := wingwire.HolderRef(holder).NodeHostParts()
	if !ok || node == "" || run.Remote() {
		return nil
	}
	event := ""
	switch kind {
	case "queued":
		event = runstate.EventAdmissionQueued
	case "grant":
		event = runstate.EventAdmissionGranted
	default:
		return nil
	}
	// safety: journal fields include other runs and process identities; only this job's wait facts are public.
	payload := map[string]any{}
	for _, key := range []string{"position", "resource", "blocking_reason", "wait_ms"} {
		if value, ok := data[key]; ok {
			payload[key] = value
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	err = c.tenant.AppendEvent(ctx, string(run), node, event, raw)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}
