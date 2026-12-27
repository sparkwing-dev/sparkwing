package localcontroller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// RecordAdmissionEvent projects this controller's machine decisions into its run stream and starts a job's attempt
// no earlier than its grant.
func (c *localController) RecordAdmissionEvent(ctx context.Context, holder, kind string, at time.Time, data map[string]any) error {
	ref := wingwire.HolderRef(holder)
	run := ref.RunID()
	if run.Remote() {
		return nil
	}
	encoded, ok := strings.CutPrefix(holder, string(run)+"/node-host/")
	if !ok {
		return nil
	}
	node, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	if len(node) == 0 {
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
	for _, key := range []string{"position", "key", "resource", "blocking_reason", "wait_ms"} {
		if value, ok := data[key]; ok {
			payload[key] = value
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// safety: a run past its event limits refuses the event, so the attempt start commits before it.
	var startErr error
	if event == runstate.EventAdmissionGranted {
		startErr = c.tenant.StartAttemptAtGrant(ctx, runspec.NodeRef{RunID: runspec.RunID(run), NodeID: runspec.NodeID(node)}, at)
		if errors.Is(startErr, store.ErrNotFound) {
			return nil
		}
	}
	err = c.tenant.AppendEvent(ctx, string(run), string(node), event, raw)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return errors.Join(startErr, err)
}
