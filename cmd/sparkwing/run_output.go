package main

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

func emitLocalRunEvent(out io.Writer, format, event, run, pipeline, status string) error {
	attrs := map[string]string{"run_id": run, "pipeline": pipeline}
	if status != "" {
		attrs["status"] = status
		attrs["status_command"] = followUpCommand("runs status --run %s", run)
		attrs["logs_command"] = followUpCommand("runs logs --run %s", run)
	}
	if format == "json" {
		return json.NewEncoder(out).Encode(struct {
			Time  time.Time         `json:"ts"`
			Event string            `json:"event"`
			Attrs map[string]string `json:"attrs"`
		}{time.Now().UTC(), event, attrs})
	}
	if status == "" {
		_, err := fmt.Fprintf(out, "run %s: %s started\n", opsview.DisplayText(run), opsview.DisplayText(pipeline))
		return err
	}
	_, err := fmt.Fprintf(out, "run %s: %s %s\n", opsview.DisplayText(run), opsview.DisplayText(pipeline), opsview.DisplayText(status))
	return err
}
