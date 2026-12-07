package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func runObjectStoreSettings(ctx context.Context, inv clisurface.Invocation, out io.Writer, format string, connect operatorConnector) error {
	profile := inv.Value("profile")
	set := inv.Command.Path == "sparkwing operator object-store set-retention"
	var update controllerwire.StorageRetentionUpdate
	if set {
		for _, field := range []struct {
			flag string
			days **int64
		}{
			{"run-retention-days", &update.RunRetentionDays},
			{"node-metric-retention-days", &update.NodeMetricRetentionDays},
		} {
			if inv.Has(field.flag) {
				value, err := strconv.ParseInt(inv.Value(field.flag), 10, 64)
				if err != nil {
					return &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--%s requires whole days", field.flag)}
				}
				if value < 0 || value > store.MaxRetentionDays {
					return &clisurface.UsageError{Path: inv.Command.Path, Message: fmt.Sprintf("--%s requires 0 to %d days", field.flag, store.MaxRetentionDays)}
				}
				*field.days = &value
			}
		}
		if update.RunRetentionDays == nil && update.NodeMetricRetentionDays == nil {
			return &clisurface.UsageError{Path: inv.Command.Path, Message: "specify at least one retention window"}
		}
	}
	manager, closeTransport, err := connect(ctx, profile)
	if err != nil {
		return err
	}
	defer closeTransport()

	var settings controllerwire.StorageSettings
	if set {
		settings, err = manager.UpdateStorageRetention(ctx, update)
	} else {
		settings, err = manager.ReadStorageSettings(ctx, profile == "")
	}
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(settings)
	case "plain":
		_, err = fmt.Fprintf(out, "run_retention_days\t%d\nnode_metric_retention_days\t%d\naudit_retention_days\t%d\ndatabase_alarm_bytes\t%d\ndefault_tier\t%s\n",
			settings.RunRetentionDays, settings.NodeMetricRetentionDays, settings.AuditRetentionDays, settings.DatabaseAlarmBytes, opsview.DisplayText(settings.DefaultTier))
		return err
	}
	tier := settings.DefaultTier
	if tier == "" {
		tier = "none"
	}
	_, err = fmt.Fprintf(out, "Run retention: %d days\nNode metric retention: %d days\nAudit retention: %d days\nDatabase alarm: %d bytes\nDefault tier: %s\n",
		settings.RunRetentionDays, settings.NodeMetricRetentionDays, settings.AuditRetentionDays, settings.DatabaseAlarmBytes, opsview.DisplayText(tier))
	return err
}
