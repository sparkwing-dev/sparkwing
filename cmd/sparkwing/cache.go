package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/bincache"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

var pruneCacheToLimits = bincache.PruneToLimits

type cacheStatusReport struct {
	Dir           string             `json:"dir"`
	Entries       int                `json:"entries"`
	ActiveEntries int                `json:"active_entries"`
	BusyEntries   int                `json:"busy_entries"`
	TotalBytes    int64              `json:"total_bytes"`
	MaxBytes      int64              `json:"max_bytes"`
	MaxEntries    int                `json:"max_entries"`
	OverLimit     bool               `json:"over_limit"`
	Items         []cacheStatusEntry `json:"items,omitempty"`
}

type cacheStatusEntry struct {
	Key      string `json:"key"`
	Bytes    int64  `json:"bytes"`
	LastUsed string `json:"last_used,omitempty"`
}

func runCacheStatus(inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(color.IsInteractiveStdout()))
	}
	output := inv.Output(color.IsInteractiveStdout())
	all := inv.Bool("all-entries")
	docsCache := inv.Bool("docs")
	if docsCache {
		return docsCacheStatus(output)
	}

	entries, err := bincache.ScanCache()
	if err != nil {
		return fmt.Errorf("cache status: %w", err)
	}
	status, err := bincache.Status(context.Background(), "")
	if err != nil {
		return fmt.Errorf("cache status: %w", err)
	}
	limits, err := bincache.ConfiguredLimits()
	if err != nil {
		return fmt.Errorf("cache status: %w", err)
	}

	report := cacheStatusReport{
		Dir:           bincache.CacheRoot(),
		Entries:       len(entries),
		ActiveEntries: status.ActiveEntries,
		BusyEntries:   status.BusyEntries,
		TotalBytes:    status.ObservedBytes,
		MaxBytes:      limits.MaxBytes,
		MaxEntries:    limits.MaxEntries,
	}
	report.OverLimit = (report.MaxBytes > 0 && report.TotalBytes > report.MaxBytes) ||
		(report.MaxEntries > 0 && report.Entries > report.MaxEntries)

	shown := entries
	if !all && len(shown) > 10 {
		shown = shown[:10]
	}
	for _, e := range shown {
		item := cacheStatusEntry{Key: e.Key, Bytes: e.Bytes}
		if !e.LastUsed.IsZero() {
			item.LastUsed = e.LastUsed.UTC().Format(time.RFC3339)
		}
		report.Items = append(report.Items, item)
	}

	return writeCacheOutput(output, report, func() {
		fmt.Println(color.Bold("PIPELINE BINARY CACHE"))
		fmt.Printf("  dir:      %s\n", color.Cyan(opsview.DisplayText(report.Dir)))
		if report.Entries == 0 {
			fmt.Printf("  status:   %s\n", color.Dim("(empty)"))
			return
		}
		fmt.Printf("  entries:  %d\n", report.Entries)
		fmt.Printf("  total:    %s\n", opsview.HumanBytes(report.TotalBytes))
		if report.ActiveEntries > 0 || report.BusyEntries > 0 {
			fmt.Printf("  in use:   %d active, %d busy\n", report.ActiveEntries, report.BusyEntries)
		}
		fmt.Printf("  ceiling:  %s / %s\n", limitLabel(report.MaxBytes), entryLimitLabel(report.MaxEntries))
		if report.OverLimit {
			fmt.Printf("  %s\n", color.Yellow("over ceiling -- run `"+followUpCommand("cache prune")+"`"))
		}
		fmt.Println()
		heading := fmt.Sprintf("MOST RECENTLY USED (%d managed of %d total)", len(shown), report.Entries)
		if all {
			heading = fmt.Sprintf("ALL MANAGED ENTRIES (%d)", len(entries))
		}
		fmt.Println(color.Bold(heading))
		for _, e := range shown {
			last := color.Dim("never used since build")
			if !e.LastUsed.IsZero() {
				last = humanAge(time.Since(e.LastUsed))
			}
			fmt.Printf("  %-20s %10s  %s\n", e.Key, opsview.HumanBytes(e.Bytes), last)
		}
		if !all && len(entries) > len(shown) {
			fmt.Printf("  %s\n", color.Dim(fmt.Sprintf("... and %d more (--all-entries to list)", len(entries)-len(shown))))
		}
	})
}

func runCachePrune(inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(color.IsInteractiveStdout()))
	}
	output := inv.Output(color.IsInteractiveStdout())
	maxBytesRaw := inv.Value("max-bytes")
	maxEntries := -1
	if inv.Has("max-entries") {
		maxEntries, _ = strconv.Atoi(inv.Value("max-entries"))
	}
	all, docsCache := inv.Bool("all-entries"), inv.Bool("docs")
	if docsCache {
		return docsCacheClear(output)
	}
	limits, err := bincache.ConfiguredLimits()
	if err != nil {
		return fmt.Errorf("cache prune: %w", err)
	}
	maxBytes := limits.MaxBytes
	if maxBytesRaw != "" {
		parsed, err := userconfig.ParseByteSize(maxBytesRaw)
		if err != nil {
			return fmt.Errorf("cache prune: --max-bytes: %w", err)
		}
		maxBytes = parsed
	}
	entryLimit := limits.MaxEntries
	if maxEntries >= 0 {
		entryLimit = maxEntries
	}
	result, err := pruneCacheToLimits(context.Background(), maxBytes, entryLimit, all)
	if err != nil {
		return fmt.Errorf("cache prune: %w", err)
	}
	return writeCacheOutput(output, result, func() {
		if result.PruneBusy {
			fmt.Println("prune already in progress")
			return
		}
		fmt.Printf("removed: %s across %d entries\n", opsview.HumanBytes(result.LogicalRemovedBytes), result.ReclaimedEntries)
		fmt.Printf("examined: %d, active skipped: %d, busy skipped: %d\n",
			result.ExaminedEntries, result.ActiveSkippedEntries, result.BusySkippedEntries)
		fmt.Printf("goal satisfied: %t\n", result.GoalSatisfied)
	})
}

func writeCacheOutput(output string, payload any, pretty func()) error {
	switch output {
	case "json":
		return json.NewEncoder(os.Stdout).Encode(payload)
	case "plain":
		switch report := payload.(type) {
		case cacheStatusReport:
			fmt.Println(report.Dir)
		case bincache.PruneResult:
			fmt.Println(report.ReclaimedEntries)
		default:
			return fmt.Errorf("cache: no plain value for %T", payload)
		}
	default:
		pretty()
	}
	return nil
}

func limitLabel(n int64) string {
	if n <= 0 {
		return "unlimited"
	}
	return opsview.HumanBytes(n)
}

func entryLimitLabel(n int) string {
	if n <= 0 {
		return "unlimited entries"
	}
	return fmt.Sprintf("%d entries", n)
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
