package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

type scheduleOptions struct {
	format      string
	fires, next int
	override    cronspec.Override
	action      string
}

func parseScheduleOptions(inv clisurface.Invocation) (scheduleOptions, error) {
	opts := scheduleOptions{format: inv.Output(color.IsInteractiveStdout()), fires: 10}
	invalid := func(message string) (scheduleOptions, error) {
		return opts, &clisurface.UsageError{Path: inv.Command.Path, Message: message}
	}
	for name, target := range map[string]*int{"fires": &opts.fires, "next": &opts.next} {
		if inv.Has(name) {
			n, err := strconv.Atoi(inv.Value(name))
			if err != nil || n < 0 || name == "next" && n == 0 {
				qualifier := "nonnegative"
				if name == "next" {
					qualifier = "positive"
				}
				return invalid("--" + name + " requires a " + qualifier + " integer")
			}
			*target = n
		}
	}
	reports := 0
	for _, name := range []string{"all", "timer", "next"} {
		if inv.Bool(name) || name == "next" && inv.Has(name) {
			reports++
		}
	}
	if strings.HasSuffix(inv.Command.Path, " list") && reports > 1 {
		return invalid("--all, --timer and --next select separate reports")
	}
	if inv.Has("next") && inv.Has("fires") {
		return invalid("--next and --fires select separate reports")
	}
	if inv.Bool("all-repos") && inv.Has("schedule") {
		return invalid("--all-repos and --schedule select separate scopes")
	}
	if !strings.HasSuffix(inv.Command.Path, " set") {
		return opts, nil
	}
	for _, name := range []string{"pin", "unpin", "reset"} {
		if inv.Bool(name) {
			if opts.action != "" {
				return invalid("--pin, --unpin and --reset each stand alone")
			}
			opts.action = name
		}
	}
	for name, target := range map[string]**string{"cron": &opts.override.Cron, "tz": &opts.override.TZ, "overlap": &opts.override.Overlap, "catch-up": &opts.override.CatchUp} {
		if inv.Has(name) {
			value := inv.Value(name)
			*target = &value
		}
	}
	if inv.Has("arg") {
		args := map[string]string{}
		for _, pair := range inv.Flags["arg"] {
			if pair == "" {
				if len(inv.Flags["arg"]) != 1 {
					return invalid("an empty --arg must stand alone")
				}
				continue
			}
			key, value, ok := strings.Cut(pair, "=")
			if !ok || strings.TrimSpace(key) == "" {
				return invalid("--arg requires KEY=VALUE")
			}
			if _, exists := args[key]; exists {
				return invalid("--arg repeats an argument name")
			}
			args[key] = value
		}
		opts.override.Args = &args
	}
	hasEdit := opts.override.Cron != nil || opts.override.TZ != nil || opts.override.Overlap != nil || opts.override.CatchUp != nil || opts.override.Args != nil
	if opts.action != "" {
		if hasEdit {
			return invalid("--pin, --unpin and --reset cannot be combined with cadence edits")
		}
		return opts, nil
	}
	if err := opts.override.Validate(); err != nil {
		return invalid(err.Error())
	}
	return opts, nil
}

func runSchedules(ctx context.Context, inv clisurface.Invocation) error {
	command := defaultScheduleCommand()
	command.connect = func(ctx context.Context, profile string) (scheduleConnection, error) {
		return connectSchedules(ctx, profile, connectorFor(inv.Command.Path))
	}
	return runScheduleCommand(ctx, inv, os.Stdout, command)
}

func runScheduleCommand(ctx context.Context, inv clisurface.Invocation, out io.Writer, command scheduleCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if inv.Help() || inv.Command.Path == "sparkwing schedules" {
		return writeCommandHelp(surfaceHelp(inv.Command), out, inv.Output(color.IsInteractiveStdout()))
	}
	opts, err := parseScheduleOptions(inv)
	if err != nil {
		return err
	}
	if err := validateScheduleScope(inv, opts); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, scheduleOperationTimeout)
	defer cancel()
	if inv.Command.Path == "sparkwing schedules install" {
		return installSchedules(ctx, inv, opts, out, command)
	}
	if inv.Value("profile") == "" && (inv.Command.Path == "sparkwing schedules uninstall" || opts.action == "pin" || opts.action == "unpin") {
		return changeLocalSchedules(ctx, inv, opts, out, command)
	}
	if inv.Command.Path == "sparkwing schedules uninstall" && len(inv.Flags["schedule"]) == 0 {
		return uninstallRepositorySchedules(ctx, inv, opts, out, command)
	}
	connection, err := command.connect(ctx, inv.Value("profile"))
	if err != nil {
		return err
	}
	defer connection.close()
	return manageSchedules(ctx, inv, connection.manager, out)
}

func manageSchedules(ctx context.Context, inv clisurface.Invocation, manager controllerwire.ScheduleManager, out io.Writer) error {
	opts, err := parseScheduleOptions(inv)
	if err != nil {
		return err
	}
	if inv.Command.Path == "sparkwing schedules list" {
		return listSchedules(ctx, inv, opts, manager, out)
	}
	rows, err := selectSchedules(ctx, inv, opts, manager)
	if err != nil {
		return err
	}
	for _, detail := range rows {
		row := detail.Schedule
		var result any
		plain := row.ID
		verb := strings.TrimPrefix(inv.Command.Path, "sparkwing schedules ")
		switch verb {
		case "show":
			if opts.next > 0 {
				if err := renderScheduleNext(out, detail.Upcoming, row.ID, row.Name, opts.format); err != nil {
					return err
				}
				continue
			}
			if opts.format == "pretty" {
				if err := renderScheduleDetail(out, detail); err != nil {
					return err
				}
				continue
			}
			result = detail
		case "pause", "resume":
			result, err = manager.SetSchedulePaused(ctx, row.ID, verb == "pause")
		case "set":
			if opts.action == "reset" {
				result, err = manager.ResetSchedule(ctx, row.ID)
			} else {
				result, err = manager.OverrideSchedule(ctx, row.ID, opts.override)
			}
		case "run":
			var launched controllerwire.ScheduleRun
			launched, err = manager.RunSchedule(ctx, row.ID, rand.Text())
			result = launched
			plain = launched.RunID
		case "uninstall":
			result, err = manager.DeleteSchedule(ctx, row.ID)
		default:
			return fmt.Errorf("unsupported schedule operation")
		}
		if err != nil {
			return err
		}
		if err := renderScheduleRecord(out, result, plain, opts.format); err != nil {
			return err
		}
	}
	return nil
}

func selectSchedules(ctx context.Context, inv clisurface.Invocation, opts scheduleOptions, manager controllerwire.ScheduleManager) ([]controllerwire.DetailView, error) {
	var rows []controllerwire.DetailView
	seen := map[string]bool{}
	query := controllerwire.ScheduleReadQuery{Fires: 0}
	if strings.HasSuffix(inv.Command.Path, " show") {
		query.Fires = opts.fires
		query.Next = opts.next
	}
	for _, name := range inv.Flags["schedule"] {
		detail, err := manager.ReadSchedule(ctx, name, query)
		if err != nil {
			return nil, err
		}
		if !seen[detail.Schedule.ID] {
			rows = append(rows, detail)
			seen[detail.Schedule.ID] = true
		}
	}
	return rows, nil
}

type scheduleSummary struct {
	ID            string  `json:"id"`
	Owner         string  `json:"owner"`
	ArmedBy       string  `json:"armed_by"`
	Name          string  `json:"name"`
	Pipeline      string  `json:"pipeline"`
	Where         string  `json:"where"`
	State         string  `json:"state"`
	Paused        bool    `json:"paused"`
	Cron          string  `json:"cron"`
	TZ            string  `json:"tz"`
	LockState     string  `json:"lock_state"`
	LockRef       string  `json:"lock_ref,omitempty"`
	Overridden    bool    `json:"overridden"`
	OverrideStale bool    `json:"override_stale"`
	NextDueAt     *string `json:"next_due_at,omitempty"`
	LastFiredAt   *string `json:"last_fired_at,omitempty"`
	LastOutcome   string  `json:"last_outcome,omitempty"`
}

func summarizeSchedule(row controllerwire.ScheduleView) scheduleSummary {
	return scheduleSummary{ID: row.ID, Owner: row.Owner, ArmedBy: row.ArmedBy, Name: row.Name, Pipeline: row.Pipeline, Where: row.Where, State: row.State, Paused: row.Paused, Cron: row.Effective.Cron, TZ: row.Effective.TZ, LockState: row.Lock.State, LockRef: row.Lock.Ref, Overridden: len(row.Override.Fields) > 0, OverrideStale: row.Override.Stale, NextDueAt: row.NextDueAt, LastFiredAt: row.LastFiredAt, LastOutcome: row.LastOutcome}
}

func listSchedules(ctx context.Context, inv clisurface.Invocation, opts scheduleOptions, manager controllerwire.ScheduleManager, out io.Writer) error {
	result, err := manager.ListSchedules(ctx, controllerwire.ScheduleQuery{All: inv.Bool("all"), Next: opts.next})
	if err != nil {
		return err
	}
	if inv.Bool("timer") {
		h := result.Health
		if opts.format == "pretty" {
			err = renderScheduleHealth(out, h)
		} else {
			err = renderScheduleRecord(out, h, h.Detail, opts.format)
		}
		if err != nil {
			return err
		}
		if h.Armed > 0 && (!scheduleTimerFires(h) || h.TickStale || h.LastTick.Error != "") {
			return exitError(1, fmt.Errorf("schedule evaluator is unhealthy: %s", h.Detail))
		}
		return nil
	}
	if opts.next > 0 {
		for _, row := range result.Upcoming {
			if err := renderScheduleRecord(out, row, row.Name+"\t"+row.At, opts.format); err != nil {
				return err
			}
		}
		return nil
	}
	for _, row := range result.Schedules {
		if err := renderScheduleRecord(out, summarizeSchedule(row), row.ID, opts.format); err != nil {
			return err
		}
	}
	if len(result.Schedules) == 0 && opts.format == "pretty" {
		_, err = fmt.Fprintln(out, "no schedules are armed; run "+followUpCommand("schedules install"))
	}
	if err == nil && result.Health.Armed > 0 && !scheduleTimerFires(result.Health) {
		// safety: an armed row prints its next due time, which no timer will honor here.
		warnings := io.Writer(os.Stderr)
		if opts.format == "pretty" {
			warnings = out
		}
		_, err = fmt.Fprintf(warnings, "warning: armed schedules will not fire automatically: %s\n", opsview.DisplayText(result.Health.Detail))
	}
	return err
}

// safety: an installed timer whose activation could not be read still counts while its ticks land;
// one the service manager reports as off does not.
func scheduleTimerFires(h controllerwire.HealthView) bool {
	return h.Timer.Installed && !h.Timer.Foreign && !h.Timer.Stale && (h.Timer.Enabled || h.Timer.ActivationUnknown && !h.TickStale)
}

func renderScheduleRecord(out io.Writer, value any, plain, format string) error {
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(value)
	case "plain":
		if row, ok := value.(controllerwire.ScheduleUpcoming); ok {
			_, err := fmt.Fprintf(out, "%s\t%s\n", opsview.DisplayText(row.Name), opsview.DisplayText(row.At))
			return err
		}
		_, err := fmt.Fprintln(out, opsview.DisplayText(plain))
		return err
	}
	switch row := value.(type) {
	case controllerwire.ScheduleView:
		return renderScheduleRecord(out, summarizeSchedule(row), row.ID, "pretty")
	case scheduleSummary:
		next := "-"
		if row.NextDueAt != nil {
			next = *row.NextDueAt
		}
		override := ""
		if row.Overridden {
			override = " override"
		}
		if row.OverrideStale {
			override += " (declaration changed)"
		}
		_, err := fmt.Fprintf(out, "%s  %s  %s  %s  %s %s  %s  next %s%s  owner %s  armed by %s\n", opsview.DisplayText(row.ID), opsview.DisplayText(row.Name), opsview.DisplayText(row.Cron), opsview.DisplayText(row.TZ), opsview.DisplayText(row.LockState), opsview.DisplayText(row.LockRef), opsview.DisplayText(row.State), opsview.DisplayText(next), override, opsview.DisplayText(row.Owner), opsview.DisplayText(row.ArmedBy))
		return err
	case controllerwire.ScheduleRun:
		_, err := fmt.Fprintf(out, "run %s submitted (%s)\n  follow: %s\n", opsview.DisplayText(row.RunID), opsview.DisplayText(row.Schedule.Name), followUpCommand("runs logs --run %s --follow", opsview.DisplayText(row.RunID)))
		return err
	case controllerwire.ScheduleDeletion:
		state := "already absent"
		if row.Deleted {
			state = "disarmed"
		}
		_, err := fmt.Fprintf(out, "%s: %s\n", opsview.DisplayText(row.ScheduleID), state)
		return err
	case controllerwire.ScheduleUpcoming:
		_, err := fmt.Fprintf(out, "%s  %s\n", opsview.DisplayText(row.At), opsview.DisplayText(row.Name))
		return err
	default:
		return fmt.Errorf("unsupported schedule display")
	}
}

func renderScheduleNext(out io.Writer, times []string, id, name, format string) error {
	for _, at := range times {
		row := controllerwire.ScheduleUpcoming{Schedule: id, Name: name, At: at}
		if err := renderScheduleRecord(out, row, name+"\t"+at, format); err != nil {
			return err
		}
	}
	return nil
}

func renderScheduleHealth(out io.Writer, h controllerwire.HealthView) error {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "timer\t%s\nunit\t%s\nbinary\t%s\nlast tick\t%s\ntick error\t%s\nschedules\t%d armed, %d paused, %d undeclared\nlocks\t%d pinned, %d following, %d missing\n", opsview.DisplayText(h.Timer.Detail), opsview.DisplayText(h.Timer.Path), opsview.DisplayText(h.Timer.Binary), opsview.DisplayText(h.LastTick.At), opsview.DisplayText(h.LastTick.Error), h.Armed, h.Paused, h.Undeclared, h.Locked, h.Following, h.MissingBinary)
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "%s\n%s\n", opsview.DisplayText(h.Detail), opsview.DisplayText(h.Remedy))
	return err
}

func renderScheduleDetail(out io.Writer, detail controllerwire.DetailView) error {
	row := detail.Schedule
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "schedule\t%s\nname\t%s\nrepo\t%s\npipeline\t%s\nwhere\t%s\nstate\t%s\nlock\t%s %s\nbinary\t%s\ndigest\t%s\nlast run\t%s\nlast outcome\t%s\n", opsview.DisplayText(row.ID), opsview.DisplayText(row.Name), opsview.DisplayText(row.RepoPath), opsview.DisplayText(row.Pipeline), opsview.DisplayText(row.Where), opsview.DisplayText(row.State), opsview.DisplayText(row.Lock.State), opsview.DisplayText(row.Lock.Ref), opsview.DisplayText(row.Lock.Binary), opsview.DisplayText(row.Lock.Digest), opsview.DisplayText(row.LastRunID), opsview.DisplayText(row.LastOutcome))
	fmt.Fprintf(tw, "owner\t%s\narmed by\t%s\n", opsview.DisplayText(row.Owner), opsview.DisplayText(row.ArmedBy))
	fmt.Fprintln(tw, "FIELD\tDECLARED\tOVERRIDE\tEFFECTIVE")
	fmt.Fprintf(tw, "cron\t%s\t%s\t%s\ntz\t%s\t%s\t%s\noverlap\t%s\t%s\t%s\ncatch up\t%s\t%s\t%s\nargs\t%s\t%s\t%s\n", opsview.DisplayText(row.Cron), opsview.DisplayText(row.Override.Cron), opsview.DisplayText(row.Effective.Cron), opsview.DisplayText(row.TZ), opsview.DisplayText(row.Override.TZ), opsview.DisplayText(row.Effective.TZ), opsview.DisplayText(row.Overlap), opsview.DisplayText(row.Override.Overlap), opsview.DisplayText(row.Effective.Overlap), time.Duration(row.CatchUpNS), time.Duration(row.Override.CatchUpNS), time.Duration(row.Effective.CatchUpNS), opsview.DisplayText(renderScheduleArgs(row.Args)), opsview.DisplayText(renderScheduleArgs(row.Override.Args)), opsview.DisplayText(renderScheduleArgs(row.Effective.Args)))
	if row.Override.Stale {
		fmt.Fprintln(tw, "override\tdeclaration changed; run "+followUpCommand("schedules install"))
	}
	fmt.Fprintln(tw, "DUE\tDECIDED\tOUTCOME\tRUN\tSTATUS\tDETAIL")
	for _, fire := range detail.Fires {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", opsview.DisplayText(fire.DueAt), opsview.DisplayText(fire.DecidedAt), opsview.DisplayText(fire.Outcome), opsview.DisplayText(fire.RunID), opsview.DisplayText(fire.RunStatus), opsview.DisplayText(fire.Detail))
	}
	return tw.Flush()
}

func renderScheduleArgs(display controllerwire.ScheduleArgs) string {
	args := display.Values()
	if len(args) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+args[key])
	}
	return strings.Join(pairs, ", ")
}
