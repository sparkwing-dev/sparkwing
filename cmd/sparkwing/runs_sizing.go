package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

func observeSizing(ctx context.Context, inv clisurface.Invocation, manager controllerwire.SizingManager, out io.Writer) error {
	o, err := parseRunStatistics(inv, time.Now())
	if err != nil {
		return err
	}
	if o.reset {
		summary, err := manager.ResetSizing(ctx, controllerwire.SizingReset{Pipeline: o.query.Pipeline, AllPipelines: o.all})
		if err != nil {
			return err
		}
		return writeSizingReset(out, summary, o.format)
	}
	rows, err := readSizing(ctx, manager, controllerwire.SizingQuery{Pipeline: o.query.Pipeline, Limit: 100})
	if err != nil {
		return err
	}
	if o.format == "json" {
		for _, row := range rows {
			if err := json.NewEncoder(out).Encode(row); err != nil {
				return err
			}
		}
		return nil
	}
	if o.format == "plain" {
		for _, row := range rows {
			if _, err := fmt.Fprintln(out, opsview.DisplayText(row.Pipeline)); err != nil {
				return err
			}
		}
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PIPELINE/JOB\tSOURCE\tP50/P99\tCPU P50/P95/PEAK\tCPU CHARGE\tMEM P50/P95/PEAK\tSAMPLES")
	for _, row := range rows {
		writeSizingRow(tw, row.Pipeline, row.Charge.Source, fmt.Sprintf("%.1f", row.Charge.Cores), row.Rollup)
		for _, job := range row.Jobs {
			writeSizingRow(tw, "  "+job.JobID, "-", "-", &job.SizingMeasurements)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return nil
}

func readSizing(ctx context.Context, manager controllerwire.SizingManager, q controllerwire.SizingQuery) ([]controllerwire.SizingDetail, error) {
	var rows []controllerwire.SizingDetail
	cursors := map[string]bool{q.Cursor: true}
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := manager.ListSizing(ctx, q)
		if err != nil {
			return nil, err
		}
		if len(page.Sizing) > q.Limit || page.Truncated && (page.NextCursor == "" || cursors[page.NextCursor]) || !page.Truncated && page.NextCursor != "" {
			return nil, invalidObservation("sizing pagination is inconsistent")
		}
		for _, row := range page.Sizing {
			if row.Pipeline == "" || row.Charge.Source == "" || seen[row.Pipeline] {
				return nil, invalidObservation("sizing has missing or repeated identities")
			}
			seen[row.Pipeline] = true
			jobs := map[string]bool{}
			for _, job := range row.Jobs {
				if job.JobID == "" || jobs[job.JobID] {
					return nil, invalidObservation("sizing has missing or repeated jobs")
				}
				jobs[job.JobID] = true
			}
			rows = append(rows, row)
		}
		if !page.Truncated {
			break
		}
		cursors[page.NextCursor] = true
		q.Cursor = page.NextCursor
	}
	slices.SortFunc(rows, func(a, b controllerwire.SizingDetail) int { return strings.Compare(a.Pipeline, b.Pipeline) })
	return rows, nil
}

func writeSizingRow(out io.Writer, name, source, charge string, p *controllerwire.SizingMeasurements) {
	duration, cpu, memory, samples := "-", "-", "-", "-"
	if p != nil {
		duration = fmtDur(p.P50Duration) + "/" + fmtDur(p.P99Duration)
		cpu = fmt.Sprintf("%.1f/%.1f/%.1f", p.CPUP50, p.CPUP95, p.PeakCores)
		memory = opsview.HumanBytes(p.MemoryP50Bytes) + "/" + opsview.HumanBytes(p.MemoryP95Bytes) + "/" + opsview.HumanBytes(p.PeakMemoryBytes)
		samples = strconv.Itoa(p.SampleCount)
	}
	fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", opsview.DisplayText(name), opsview.DisplayText(source), duration, cpu, charge, memory, samples)
}

func writeSizingReset(out io.Writer, s controllerwire.SizingResetSummary, format string) error {
	if format == "json" {
		return json.NewEncoder(out).Encode(s)
	}
	if format == "plain" {
		for _, pipeline := range s.Pipelines {
			if _, err := fmt.Fprintln(out, opsview.DisplayText(pipeline)); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := fmt.Fprintf(out, "reset %d pipeline(s): dropped %d row(s), %d learned sample(s)\n", len(s.Pipelines), s.RowsDeleted, s.SamplesDropped)
	return err
}
