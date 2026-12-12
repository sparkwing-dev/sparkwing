package opsview

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func RenderQueue(w io.Writer, qs wingwire.QueueState, format string) error {
	return renderQueueAt(w, qs, format, time.Now())
}

// RenderQueueObservation includes runner waits alongside the admission queue.
func RenderQueueObservation(w io.Writer, qs wingwire.QueueState, waits []controllerwire.QueuedRunnerSlotWait, format string) error {
	if len(waits) == 0 {
		return RenderQueue(w, qs, format)
	}
	if format == "json" {
		return json.NewEncoder(w).Encode(struct {
			queueStateView
			RunnerSlotWaits []controllerwire.QueuedRunnerSlotWait `json:"runner_slot_waits"`
		}{queueStateViewOf(qs, time.Now()), waits})
	}
	if err := RenderQueue(w, qs, format); err != nil {
		return err
	}
	var rows io.Writer = w
	prefix := "runner_slot_wait\t"
	var aligned *tabwriter.Writer
	if format == "pretty" {
		if _, err := fmt.Fprintln(w, "\nWaiting for a runner claim"); err != nil {
			return err
		}
		aligned = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		rows, prefix = aligned, ""
	}
	for _, wait := range waits {
		if _, err := fmt.Fprintf(rows, "%s%s\twaiting for a runner slot (%d/%d in use)\n", prefix, DisplayText(wait.RunID), wait.Used, wait.Capacity); err != nil {
			return err
		}
	}
	if aligned != nil {
		return aligned.Flush()
	}
	return nil
}

// renderQueueAt renders a queue snapshot as of now. Every expected-finish time
// is projected from that instant, so a caller holding a fixed clock gets
// deterministic output.
func renderQueueAt(w io.Writer, qs wingwire.QueueState, format string, now time.Time) error {
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		return enc.Encode(queueStateViewOf(qs, now))
	case "plain":
		return renderQueuePlain(w, qs, now)
	default:
		return renderQueuePrettyAt(w, qs, now)
	}
}

func renderQueuePlain(w io.Writer, qs wingwire.QueueState, now time.Time) error {
	if qs.AdmissionMode != "" {
		fmt.Fprintf(w, "admission\t%s\n", qs.AdmissionMode)
	}
	for _, r := range qs.Resources {
		fmt.Fprintf(w, "resource\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Key,
			fmtAmount(r.Key, r.Capacity), fmtAmount(r.Key, r.Held),
			fmtHeadroomCell(r.Key, r.Reserved), externalAmount(r),
			fmtAmount(r.Key, resourceAvailable(r)))
	}
	if c := qs.Container; c != nil {
		fmt.Fprintf(w, "container\t%.3f\t%.3f\t%d\t%d\n",
			c.Cores, c.HostCores, c.MemoryBytes, c.HostMemoryBytes)
	}
	if qs.Budget != nil {
		fmt.Fprintf(w, "budget\t%.3f\t%.3f\t%d\t%d\t%s\t%s\t%s\n",
			qs.Budget.Cores, qs.Budget.MachineCores,
			qs.Budget.MemoryBytes, qs.Budget.MachineMemoryBytes, enforcementState(qs.Budget.Enforcement),
			orDash(qs.Budget.Source), orDash(qs.Budget.Origin))
	}
	if qs.IgnoreExternal {
		fmt.Fprintf(w, "external\tignored\t%s\n", orDash(budgetOrigin(qs.Budget)))
	}
	for _, r := range qs.Resources {
		if isHostResource(r.Key) && r.ExternalSource == wingwire.ExternalUnmeasured {
			fmt.Fprintf(w, "external\tunmeasured\t%s\n", r.Key)
		}
	}
	if qs.ExternalSampleAgeMS > 0 {
		fmt.Fprintf(w, "external-age\t%d\n", qs.ExternalSampleAgeMS)
	}
	if qs.ExternalMeasurementAgeMS > 0 {
		fmt.Fprintf(w, "external-measurement-age\t%d\n", qs.ExternalMeasurementAgeMS)
	}
	if a := qs.ExternalAttribution; a != nil {
		for _, row := range []struct {
			key   string
			count int64
		}{
			{"samples", a.Samples},
			{"attributed", a.Attributed},
			{"sampler-unreadable", a.SamplerUnreadable},
			{"runs-without-process", a.RunsWithoutProcess},
			{"runs-process-gone", a.RunsProcessGone},
			{"runs-awaiting-measure", a.RunsAwaitingMeasure},
		} {
			fmt.Fprintf(w, "external-attribution-%s\t%d\n", row.key, row.count)
		}
	}
	if n := unmeasuredWaiters(qs); n > 0 {
		fmt.Fprintf(w, "unmeasured-waiters\t%d\n", n)
	}
	for _, h := range qs.Holders {
		kind := "holder"
		if h.ConnectionOnly {
			kind = "connected"
		}
		remaining, word := holderSchedule(h)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", kind,
			h.RunID, orDash(h.ParticipantID), queueDisplayRunID(h.RunID, h.DisplayRunID),
			orDash(h.Pipeline), orDash(h.Repo), orDash(OriginWord(h.Origin)),
			fmtElapsed(h.ElapsedMS), fmtHolderCost(h),
			orDash(h.CostSource), joinKeys(h.Semaphores), stalledWord(h), orDash(queueParentID(h)),
			fmtEstimate(remaining, word), fmtFinishStamp(now, remaining, word))
	}
	for _, wt := range qs.Waiters {
		finish, word := waiterSchedule(wt)
		fmt.Fprintf(w, "waiter\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			wt.Position, wt.RunID, orDash(wt.ParticipantID),
			queueDisplayRunID(wt.RunID, wt.DisplayRunID),
			orDash(wt.Pipeline), orDash(wt.Repo), orDash(OriginWord(wt.Origin)),
			fmtCost(wt.Resources), orDash(wt.CostSource), fmtETA(wt.ExpectedStartMS),
			joinKeys(wt.WaitingOn), fmtElapsed(wt.WaitingMS), orDash(wt.BlockingReason), wt.Priority,
			fmtFinishStamp(now, finish, word))
	}
	for _, r := range qs.Runners {
		fmt.Fprintf(w, "runner\t%s\t%.3f\t%d\t%d\n", r.Name, r.Cores, r.MemoryBytes, r.QueueDepth)
	}
	return nil
}

func renderQueuePrettyAt(out io.Writer, qs wingwire.QueueState, now time.Time) error {
	holders := runningHolders(qs)
	connections := queueLifecycleConnections(qs)
	clear := ""
	if qs.ExpectedClearMS != nil && *qs.ExpectedClearMS > 0 {
		clear = fmt.Sprintf("; clears in ~%s", fmtElapsed(*qs.ExpectedClearMS))
	}
	if d := FmtDaemonHeader(qs); d != "" {
		fmt.Fprintln(out, DisplayText(d))
	}
	if cc := fmtCapacityChange(qs.CapacityChange); cc != "" {
		fmt.Fprintln(out, DisplayText(cc))
	}
	unmeasured := ""
	if n := unmeasuredWaiters(qs); n > 0 {
		unmeasured = fmt.Sprintf(" (%d unmeasured)", n)
	}
	fmt.Fprintf(out, "local admission: %d holding, %d connected, %d queued%s%s\n",
		len(holders), len(connections), len(qs.Waiters), unmeasured, clear)
	if line := FmtEventsLine(qs.Events); line != "" {
		fmt.Fprintln(out, DisplayText(line))
	}
	fmt.Fprintln(out)

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RESOURCE\tCAPACITY\tIN USE\tRESERVED\tEXTERNAL\tAVAILABLE")
	if len(qs.Resources) == 0 {
		fmt.Fprintln(tw, "(none)\t\t\t\t\t")
	}
	for _, r := range qs.Resources {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", DisplayText(r.Key),
			fmtAmount(r.Key, r.Capacity), fmtAmount(r.Key, r.Held),
			fmtHeadroomCell(r.Key, r.Reserved), externalAmount(r),
			fmtAmount(r.Key, resourceAvailable(r)))
	}
	_ = tw.Flush()
	if line := resourceLegend(qs); line != "" {
		fmt.Fprintln(out, DisplayText(line))
	}
	if line := softCoreAllowanceNote(qs, holders); line != "" {
		fmt.Fprintln(out, DisplayText(line))
	}

	if c := ContainerNote(qs.Container); c != "" {
		fmt.Fprintf(out, "%s\n", DisplayText(c))
	}
	if b := BudgetNote(qs.Budget); b != "" {
		fmt.Fprintf(out, "%s\n", DisplayText(b))
	}
	if line := externalIgnoredNote(qs); line != "" {
		fmt.Fprintln(out, DisplayText(line))
	}
	if note := externalUnmeasuredNote(qs); note != "" {
		fmt.Fprintln(out, DisplayText(note))
	}
	if note := externalAgeNote(qs); note != "" {
		fmt.Fprintln(out, DisplayText(note))
	}
	if note := externalAttributionNote(qs); note != "" {
		fmt.Fprintln(out, DisplayText(note))
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Running")
	tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tPIPELINE\tREPO\tORIGIN\tELAPSED\tREMAINING\tFINISH\tCOST\tSOURCE\tSEMAPHORES")
	if len(holders) == 0 {
		fmt.Fprintln(tw, "(none holding)\t\t\t\t\t\t\t\t\t")
	}
	for _, h := range holders {
		run := queueDisplayRunID(h.RunID, h.DisplayRunID)
		if h.Parent != "" {
			run = "  " + run + " (attached)"
		}
		if h.Stalled {
			run += " (stalled)"
		}
		if h.Contended {
			run += " (contended)"
		}
		remaining, word := holderSchedule(h)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", DisplayText(run), DisplayText(orDash(h.Pipeline)), DisplayText(orDash(h.Repo)),
			DisplayText(orDash(OriginWord(h.Origin))), fmtElapsed(h.ElapsedMS),
			fmtEstimate(remaining, word), fmtFinishClock(now, remaining, word), fmtHolderCost(h),
			DisplayText(orDash(h.CostSource)), DisplayText(orDash(joinKeys(h.Semaphores))))
	}
	_ = tw.Flush()
	if len(connections) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Connected (no resources held)")
		tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "RUN\tPIPELINE\tREPO\tORIGIN\tELAPSED\tREMAINING\tFINISH")
		for _, h := range connections {
			run := queueDisplayRunID(h.RunID, h.DisplayRunID)
			if h.Parent != "" {
				run = "  " + run + " (attached)"
			}
			remaining, word := holderSchedule(h)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", DisplayText(run), DisplayText(orDash(h.Pipeline)), DisplayText(orDash(h.Repo)),
				DisplayText(orDash(OriginWord(h.Origin))), fmtElapsed(h.ElapsedMS),
				fmtEstimate(remaining, word), fmtFinishClock(now, remaining, word))
		}
		_ = tw.Flush()
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Queued")
	tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "POS\tPRI\tCLASS\tRUN\tPIPELINE\tREPO\tORIGIN\tCOST\tSOURCE\tSTARTS IN\tFINISH\tWAITING ON\tWAITED")
	if len(qs.Waiters) == 0 {
		fmt.Fprintln(tw, "-\t-\t-\t(no one queued)\t\t\t\t\t\t\t\t\t")
	}
	for _, wt := range qs.Waiters {
		run := queueDisplayRunID(wt.RunID, wt.DisplayRunID)
		finish, word := waiterSchedule(wt)
		fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", wt.Position, wt.Priority, DisplayText(orDash(wt.Class)), DisplayText(run),
			DisplayText(orDash(wt.Pipeline)), DisplayText(orDash(wt.Repo)), DisplayText(orDash(OriginWord(wt.Origin))), fmtCost(wt.Resources),
			DisplayText(orDash(wt.CostSource)), fmtWaiterStart(wt),
			fmtFinishClock(now, finish, word),
			DisplayText(orDash(joinKeys(wt.WaitingOn))), fmtElapsed(wt.WaitingMS))
	}
	_ = tw.Flush()

	for _, wt := range qs.Waiters {
		if wt.BlockingReason != "" {
			fmt.Fprintf(out, "\n%s waiting: %s\n", DisplayText(queueDisplayRunID(wt.RunID, wt.DisplayRunID)), DisplayText(wt.BlockingReason))
		}
	}
	for _, h := range holders {
		if h.Stalled && h.Recovery != "" {
			fmt.Fprintf(out, "\n%s is stalled (idle while runs wait). Recover with:\n  %s\n", DisplayText(h.RunID), DisplayText(h.Recovery))
		}
	}
	for _, h := range holders {
		if h.Contended && h.ContentionReason != "" {
			fmt.Fprintf(out, "\n%s is contended (%s).\n", DisplayText(h.RunID), DisplayText(h.ContentionReason))
		}
	}
	for _, d := range queueDriftNotes(qs) {
		fmt.Fprintf(out, "\n%s: %s\n", DisplayText(d.runID), DisplayText(d.warning))
	}
	if len(qs.Runners) > 0 {
		fmt.Fprintln(out)
		tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "RUNNER\tFREE CORES\tFREE MEMORY\tQUEUE DEPTH")
		for _, r := range qs.Runners {
			mem := "-"
			if r.MemoryBytes > 0 {
				mem = HumanBytes(r.MemoryBytes)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\n", DisplayText(r.Name), trimFloat(r.Cores), mem, r.QueueDepth)
		}
		_ = tw.Flush()
	}
	return nil
}

// runningHolders returns the resource-holding rows the machine view presents as
// active work. Connected orchestration leases and parents waiting on child
// admission remain visible through their own queue lifecycle.
func runningHolders(qs wingwire.QueueState) []wingwire.Holder {
	return queueLifecycleRows(qs, false)
}

func queueLifecycleConnections(qs wingwire.QueueState) []wingwire.Holder {
	return queueLifecycleRows(qs, true)
}

func queueLifecycleRows(qs wingwire.QueueState, connectionOnly bool) []wingwire.Holder {
	holders := make([]wingwire.Holder, 0, len(qs.Holders))
	for _, h := range qs.Holders {
		if h.ConnectionOnly != connectionOnly {
			continue
		}
		if connectionOnly {
			holders = append(holders, h)
			continue
		}
		if !h.AdmissionWaiting {
			holders = append(holders, h)
		}
	}
	return holders
}

func resourceAvailable(r wingwire.ResourceState) float64 {
	if isHostResource(r.Key) {
		return r.Available
	}
	free := r.Capacity - r.Held
	if free < 0 {
		free = 0
	}
	return free
}

func resourceLegend(qs wingwire.QueueState) string {
	for _, r := range qs.Resources {
		if isHostResource(r.Key) {
			return "Capacity, In use, and Available come from the budgeted ledger. Reserved and External describe the whole machine."
		}
	}
	return ""
}

func softCoreAllowanceNote(qs wingwire.QueueState, holders []wingwire.Holder) string {
	var over wingwire.ResourceState
	for _, r := range qs.Resources {
		if r.Key == "cores" && r.Held > r.Capacity {
			over = r
			break
		}
	}
	if over.Key == "" {
		return ""
	}
	var estimated []string
	for _, h := range holders {
		if h.Resources.Cores > 0 && softCoreSource(h.CostSource) {
			estimated = append(estimated,
				fmt.Sprintf("%s (%s)", queueDisplayRunID(h.RunID, h.DisplayRunID), h.CostSource))
		}
	}
	// safety: a pinned grant crosses capacity from an idle ledger too, and the
	// allowance did not put it there.
	if len(estimated) == 0 {
		return ""
	}
	return fmt.Sprintf("soft-core allowance: in use %s is above capacity %s. A run priced from an estimate "+
		"is admitted only while cores in use sit at or below capacity less reserved and external, "+
		"so at most one grant crosses the line; priced from estimates: %s",
		fmtAmount(over.Key, over.Held), fmtAmount(over.Key, over.Capacity), strings.Join(estimated, ", "))
}

func softCoreSource(source string) bool {
	switch wingwire.CostSource(source) {
	case wingwire.CostSourceMeasured, wingwire.CostSourceDefault,
		wingwire.CostSourceMeasuring, wingwire.CostSourceFloor:
		return true
	}
	return false
}

func fmtHeadroomCell(key string, v float64) string {
	if !isHostResource(key) {
		return "-"
	}
	return fmtAmount(key, v)
}

func externalAmount(r wingwire.ResourceState) string {
	if !isHostResource(r.Key) {
		return "-"
	}
	switch r.ExternalSource {
	case "":
		return "unknown"
	case wingwire.ExternalUnmeasured:
		return "unmeasured"
	case wingwire.ExternalUnattributed:
		return fmtAmount(r.Key, r.External) + " (unattributed)"
	default:
		return fmtAmount(r.Key, r.External)
	}
}

func externalUnmeasuredNote(qs wingwire.QueueState) string {
	if qs.IgnoreExternal {
		return ""
	}
	var keys []string
	for _, r := range qs.Resources {
		if isHostResource(r.Key) && r.ExternalSource == wingwire.ExternalUnmeasured {
			keys = append(keys, r.Key)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	return "external: unmeasured on " + strings.Join(keys, ", ") +
		" (host sensor unavailable); no external load subtracted from available"
}

func externalAgeNote(qs wingwire.QueueState) string {
	if qs.ExternalSampleAgeMS <= 0 {
		return ""
	}
	note := "external reading: " + fmtElapsed(qs.ExternalSampleAgeMS) + " old"
	if qs.ExternalMeasurementAgeMS > 0 && qs.ExternalMeasurementAgeMS < qs.ExternalSampleAgeMS {
		note += " (host sampled " + fmtElapsed(qs.ExternalMeasurementAgeMS) + " ago)"
	}
	return note
}

func externalAttributionNote(qs wingwire.QueueState) string {
	a := qs.ExternalAttribution
	if qs.IgnoreExternal || a == nil || a.Samples == 0 || !coresExternalUnattributed(qs) {
		return ""
	}
	return "external attribution: recent CPU readings include work whose owner could not be identified" +
		" (-o plain breaks the readings down by cause)"
}

func coresExternalUnattributed(qs wingwire.QueueState) bool {
	for _, r := range qs.Resources {
		if r.Key == "cores" && r.ExternalSource == wingwire.ExternalUnattributed {
			return true
		}
	}
	return false
}

func isHostResource(key string) bool { return key == "cores" || key == "memory" }

func ContainerNote(c *wingwire.ContainerLimit) string {
	if c == nil {
		return ""
	}
	var parts []string
	if c.Cores > 0 && c.HostCores > 0 {
		parts = append(parts, fmt.Sprintf("%.1f cores (host %.1f)", c.Cores, c.HostCores))
	}
	if c.MemoryBytes > 0 && c.HostMemoryBytes > 0 {
		parts = append(parts, fmt.Sprintf("%s memory (host %s)",
			HumanBytes(c.MemoryBytes), HumanBytes(c.HostMemoryBytes)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "container limit: " + strings.Join(parts, ", ")
}

func BudgetNote(b *wingwire.BudgetState) string {
	if b == nil {
		return ""
	}
	if b.Source == string(wingwire.BudgetSourceUnset) {
		return "budget: none set (admission plans against the whole machine)"
	}
	var parts []string
	if b.MachineCores > 0 && b.Cores < b.MachineCores {
		parts = append(parts, fmt.Sprintf("%.1f cores (machine %.1f)", b.Cores, b.MachineCores))
	}
	if b.MachineMemoryBytes > 0 && b.MemoryBytes < b.MachineMemoryBytes {
		parts = append(parts, fmt.Sprintf("%s memory (machine %s)",
			HumanBytes(b.MemoryBytes), HumanBytes(b.MachineMemoryBytes)))
	}
	if len(parts) == 0 && b.Source == "" {
		return ""
	}
	note := "budget"
	if len(parts) > 0 {
		note += " " + strings.Join(parts, ", ")
	} else {
		note += ": no capacity cap"
	}
	if e := b.Enforcement; e != nil {
		note += "; " + enforcementNote(e)
	}
	if src := budgetSourceLabel(b); src != "" {
		note += " (" + src + ")"
	}
	return note
}

func enforcementNote(e *wingwire.BudgetEnforcement) string {
	if !e.Applied {
		reason := e.Reason
		if reason == "" {
			reason = "no OS limit observed"
		}
		return "not enforced (" + reason + "); admission cap only"
	}
	var limits []string
	if e.CPUCores > 0 {
		limits = append(limits, fmt.Sprintf("%.1f cores", e.CPUCores))
	}
	if e.MemoryBytes > 0 {
		limits = append(limits, HumanBytes(e.MemoryBytes)+" memory")
	}
	note := "OS-enforced: runner jobs capped at " + strings.Join(limits, ", ")
	if e.Nice > 0 {
		note += fmt.Sprintf(", nice %d", e.Nice)
	}
	return note
}

func enforcementState(e *wingwire.BudgetEnforcement) string {
	switch {
	case e == nil:
		return "-"
	case e.Applied:
		return "enforced"
	default:
		return "not-enforced"
	}
}

func budgetOrigin(b *wingwire.BudgetState) string {
	if b == nil {
		return ""
	}
	return b.Origin
}

func budgetSourceLabel(b *wingwire.BudgetState) string {
	if b == nil {
		return ""
	}
	switch wingwire.BudgetSource(b.Source) {
	case wingwire.BudgetSourceConfig:
		return "from config " + b.Origin
	case wingwire.BudgetSourceEnv:
		return "from " + b.Origin + " in the environment of whatever spawned the daemon"
	case wingwire.BudgetSourceFlag:
		return "from the daemon's " + b.Origin + " flag"
	case wingwire.BudgetSourceUnknown:
		return "source unrecorded: set directly by the binary that started the daemon"
	default:
		return ""
	}
}

func externalIgnoredNote(qs wingwire.QueueState) string {
	if !qs.IgnoreExternal {
		return ""
	}
	note := "external: ignored (operator setting"
	if src := budgetSourceLabel(qs.Budget); src != "" {
		note += ", " + src
	}
	return note + ")"
}

type queueDriftNote struct {
	runID   string
	warning string
}

func queueDriftNotes(qs wingwire.QueueState) []queueDriftNote {
	var notes []queueDriftNote
	for _, h := range qs.Holders {
		if h.DriftWarning != "" {
			notes = append(notes, queueDriftNote{h.RunID, h.DriftWarning})
		}
	}
	for _, wt := range qs.Waiters {
		if wt.DriftWarning != "" {
			notes = append(notes, queueDriftNote{wt.RunID, wt.DriftWarning})
		}
	}
	return notes
}

func FmtDaemonHeader(qs wingwire.QueueState) string {
	if qs.DaemonVersion == "" && qs.DaemonUptimeMS <= 0 && qs.AdmissionMode == "" {
		return ""
	}
	version := qs.DaemonVersion
	if version == "" {
		version = "unknown"
	}
	up := "just started"
	if qs.DaemonUptimeMS > 0 {
		up = "up " + (time.Duration(qs.DaemonUptimeMS) * time.Millisecond).Round(time.Second).String()
	}
	header := fmt.Sprintf("daemon %s, %s", version, up)
	if qs.AdmissionMode != "" {
		header += ", admission " + qs.AdmissionMode
	}
	return header
}

func fmtCapacityChange(cc *wingwire.CapacityChange) string {
	if cc == nil || cc.FromCores == cc.ToCores {
		return ""
	}
	return fmt.Sprintf("capacity changed: %s -> %s cores", trimFloat(cc.FromCores), trimFloat(cc.ToCores))
}

func FmtEventsLine(ev *wingwire.EventsWindow) string {
	if ev == nil || (ev.Runs == 0 && len(ev.Evictions) == 0 && ev.QueueTimeouts == 0 &&
		ev.Cancellations == 0 && ev.Contended == 0 && ev.Backfills == 0 && ev.BackfillProtections == 0 &&
		ev.Reprioritized == 0) {
		return ""
	}
	span := (time.Duration(ev.WindowMS) * time.Millisecond).Round(time.Hour)
	label := span.String()
	if h := int(span.Hours()); h > 0 {
		label = fmt.Sprintf("%dh", h)
	}
	parts := []string{fmt.Sprintf("%d %s", ev.Runs, pluralWord(ev.Runs, "run", "runs"))}
	if ev.Runs > 0 {
		parts = append(parts, fmt.Sprintf("median wait %s",
			(time.Duration(ev.MedianWaitMS)*time.Millisecond).Round(time.Second)))
	}
	if n := totalEvictions(ev.Evictions); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s (%s)", n, pluralWord(n, "eviction", "evictions"),
			evictionKeys(ev.Evictions)))
	}
	if ev.QueueTimeouts > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", ev.QueueTimeouts,
			pluralWord(ev.QueueTimeouts, "queue-timeout", "queue-timeouts")))
	}
	if ev.Cancellations > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", ev.Cancellations,
			pluralWord(ev.Cancellations, "cancellation", "cancellations")))
	}
	if ev.Contended > 0 {
		parts = append(parts, fmt.Sprintf("%d contended", ev.Contended))
	}
	if ev.Backfills > 0 {
		parts = append(parts, fmt.Sprintf("%d younger %s", ev.Backfills,
			pluralWord(ev.Backfills, "backfill", "backfills")))
	}
	if ev.BackfillProtections > 0 {
		parts = append(parts, fmt.Sprintf("%d %s protected", ev.BackfillProtections,
			pluralWord(ev.BackfillProtections, "waiter", "waiters")))
	}
	if ev.Reprioritized > 0 {
		parts = append(parts, fmt.Sprintf("%d reprioritized", ev.Reprioritized))
	}
	out := "last " + label + ": "
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

func totalEvictions(counts []wingwire.EvictionCount) int {
	n := 0
	for _, c := range counts {
		n += c.Count
	}
	return n
}

func evictionKeys(counts []wingwire.EvictionCount) string {
	if len(counts) == 1 {
		return "key: " + counts[0].Key
	}
	out := "keys: "
	for i, c := range counts {
		if i > 0 {
			out += ", "
		}
		out += c.Key
	}
	return out
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func fmtHolderCost(h wingwire.Holder) string {
	if h.Parent != "" {
		return "-"
	}
	return fmtCost(h.Resources)
}

// The three reasons a cell carries no estimate. estimateUnmeasured means the
// row's own profile is missing; estimatePastP50, that the run has already
// outlived the profile it has, which a p50 no longer predicts; and
// estimateUnknown, that the daemon could not project this row's start, which
// happens to a fully measured waiter when a run ahead of it has no usable
// estimate of its own.
const (
	estimateUnmeasured = "unmeasured"
	estimatePastP50    = "past p50"
	estimateUnknown    = "unknown"
)

// holderSchedule is how long a running row has left, or the word naming the
// measurement that would have produced it. Exactly one of the two is set, so
// no caller can print a word beside a number that contradicts it.
func holderSchedule(h wingwire.Holder) (*int64, string) {
	if h.ExpectedDurationMS <= 0 {
		return nil, estimateUnmeasured
	}
	remaining := h.ExpectedDurationMS - h.ElapsedMS
	if remaining <= 0 {
		return nil, estimatePastP50
	}
	return &remaining, ""
}

// waiterSchedule is when a queued row is expected to finish, or the word
// naming the measurement that would have produced it. A finish at or before
// the snapshot is refused: the daemon does not produce one, and printing a
// finish already in the past would be worse than saying nothing.
func waiterSchedule(wt wingwire.Waiter) (*int64, string) {
	if wt.ExpectedDurationMS <= 0 {
		return nil, estimateUnmeasured
	}
	if wt.ExpectedStartMS == nil {
		return nil, estimateUnknown
	}
	finish := *wt.ExpectedStartMS + wt.ExpectedDurationMS
	if finish <= 0 {
		return nil, estimateUnknown
	}
	return &finish, ""
}

func unmeasuredWaiters(qs wingwire.QueueState) int {
	n := 0
	for _, wt := range qs.Waiters {
		if wt.ExpectedDurationMS <= 0 {
			n++
		}
	}
	return n
}

// fmtWaiterStart names why a start is missing where the plain record's ETA
// column keeps its established "-".
func fmtWaiterStart(wt wingwire.Waiter) string {
	if wt.ExpectedStartMS == nil {
		return estimateUnknown
	}
	return fmtETA(wt.ExpectedStartMS)
}

func fmtEstimate(ms *int64, word string) string {
	if ms == nil {
		return word
	}
	return fmtElapsed(*ms)
}

func fmtFinishClock(now time.Time, ms *int64, word string) string {
	if ms == nil {
		return word
	}
	at := finishAt(now, *ms)
	switch {
	case at.Year() != now.Year():
		return at.Format("Jan 2 2006 15:04")
	case at.YearDay() != now.YearDay():
		return at.Format("Jan 2 15:04")
	default:
		return at.Format("15:04:05")
	}
}

// fmtFinishStamp is the plain record's clock cell. It keeps one shape whatever
// the date, because the pretty view's shorter forms would hand a script parsing
// that column a different layout after midnight.
func fmtFinishStamp(now time.Time, ms *int64, word string) string {
	if ms == nil {
		return word
	}
	return finishAt(now, *ms).Format(time.RFC3339)
}

func finishAt(now time.Time, ms int64) time.Time {
	return now.Add(time.Duration(ms) * time.Millisecond).Round(time.Second)
}

func fmtRFC3339(now time.Time, ms *int64) string {
	if ms == nil {
		return ""
	}
	return finishAt(now, *ms).Format(time.RFC3339)
}

// holderView adds the schedule a client would otherwise compute from
// expected_duration_ms and elapsed_ms. The fields are absent when no estimate
// exists, which is either a holder with no profile or one already past its
// p50; expected_duration_ms against elapsed_ms tells the two apart.
// ExpectedFinishMS repeats ExpectedRemainingMS, so one field name carries the
// finish estimate on both holder and waiter rows.
type holderView struct {
	wingwire.Holder
	ExpectedRemainingMS *int64 `json:"expected_remaining_ms,omitempty"`
	ExpectedFinishMS    *int64 `json:"expected_finish_ms,omitempty"`
	ExpectedFinishAt    string `json:"expected_finish_at,omitempty"`
}

// waiterView adds the clock time behind expected_start_ms and the finish that
// follows it. The fields are absent when no estimate exists, which is either a
// waiter with no profile or one the daemon could not place behind the runs
// ahead of it; expected_duration_ms tells the two apart.
type waiterView struct {
	wingwire.Waiter
	ExpectedStartAt  string `json:"expected_start_at,omitempty"`
	ExpectedFinishMS *int64 `json:"expected_finish_ms,omitempty"`
	ExpectedFinishAt string `json:"expected_finish_at,omitempty"`
}

type queueStateView struct {
	wingwire.QueueState
	Holders           []holderView `json:"holders,omitempty"`
	Waiters           []waiterView `json:"waiters,omitempty"`
	UnmeasuredWaiters int          `json:"unmeasured_waiters,omitempty"`
}

func queueStateViewOf(qs wingwire.QueueState, now time.Time) queueStateView {
	view := queueStateView{QueueState: qs, UnmeasuredWaiters: unmeasuredWaiters(qs)}
	for _, h := range qs.Holders {
		remaining, _ := holderSchedule(h)
		view.Holders = append(view.Holders, holderView{
			Holder:              h,
			ExpectedRemainingMS: remaining,
			ExpectedFinishMS:    remaining,
			ExpectedFinishAt:    fmtRFC3339(now, remaining),
		})
	}
	for _, wt := range qs.Waiters {
		finish, _ := waiterSchedule(wt)
		view.Waiters = append(view.Waiters, waiterView{
			Waiter:           wt,
			ExpectedStartAt:  fmtRFC3339(now, wt.ExpectedStartMS),
			ExpectedFinishMS: finish,
			ExpectedFinishAt: fmtRFC3339(now, finish),
		})
	}
	return view
}

func fmtETA(ms *int64) string {
	if ms == nil {
		return "-"
	}
	if *ms <= 0 {
		return "now"
	}
	return (time.Duration(*ms) * time.Millisecond).Round(time.Second).String()
}

func fmtAmount(key string, v float64) string {
	if key == "memory" {
		return HumanBytes(int64(v))
	}
	return trimFloat(v)
}

func fmtCost(r wingwire.HostResources) string {
	out := trimFloat(r.Cores) + " cores"
	if r.MemoryBytes > 0 {
		out += ", " + HumanBytes(r.MemoryBytes)
	}
	return out
}

func fmtElapsed(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

func trimFloat(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	if math.Round(v*1000) != math.Round(v*100)*10 {
		return fmt.Sprintf("%.3f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

func joinKeys(keys []string) string {
	out := ""
	for i, k := range keys {
		if i > 0 {
			out += ","
		}
		out += k
	}
	return out
}

func OriginWord(o wingwire.Origin) string {
	if o == "" {
		return string(wingwire.OriginLocal)
	}
	return string(o)
}

func stalledWord(h wingwire.Holder) string {
	switch {
	case h.Stalled:
		return "stalled"
	case h.Contended:
		return "contended"
	default:
		return "live"
	}
}

// HumanBytes formats a byte count with binary units.
func HumanBytes(n int64) string {
	const (
		kib = 1 << 10
		mib = 1 << 20
		gib = 1 << 30
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func queueDisplayRunID(runID, displayRunID string) string {
	if displayRunID != "" {
		return displayRunID
	}
	return runID
}

func queueParentID(h wingwire.Holder) string {
	if h.ParentParticipantID != "" {
		return h.ParentParticipantID
	}
	return h.Parent
}
