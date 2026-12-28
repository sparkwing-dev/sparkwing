package nodehost

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestJobMetricsRecordDaemonReadings(t *testing.T) {
	down := errors.New("connection refused")
	busy := &wingwire.ProcessUsage{CPUMeasured: true, MemoryMeasured: true, CurrentCPUCores: 1.2346, CurrentMemoryBytes: 2048}
	unmeasured := &wingwire.ProcessUsage{MemoryMeasured: true, CurrentMemoryBytes: 2048}
	type reading struct {
		usage           *wingwire.ProcessUsage
		read, delivered error
	}
	lossy := func(lost, total int) []reading {
		readings := slices.Repeat([]reading{{usage: busy}}, total)
		for i := range lost {
			readings[total/2+i].delivered = down
		}
		return readings
	}
	for _, tc := range []struct {
		name string
		// safety: readings ends with the one taken when the job finishes; the others are one interval apart.
		readings  []reading
		intervals int
		partial   bool
	}{
		{name: "job shorter than one interval", readings: []reading{{usage: busy}}, intervals: 1},
		{name: "job the daemon never measured", readings: []reading{{}}},
		{name: "every reading", readings: []reading{{usage: busy}, {usage: busy}, {usage: busy}}, intervals: 3},
		{name: "readings before the daemon measures CPU", readings: []reading{{}, {usage: unmeasured}, {usage: busy}}, intervals: 1},
		{name: "reading missing after measurement began", readings: []reading{{usage: busy}, {usage: unmeasured}, {usage: busy}}, intervals: 2, partial: true},
		{name: "daemon unreachable for one reading", readings: []reading{{read: down}, {usage: busy}}, intervals: 1, partial: true},
		{name: "last reading undelivered", readings: []reading{{usage: busy}, {usage: busy, delivered: down}}, intervals: 1, partial: true},
		{name: "one in a hundred lost", readings: lossy(1, 100), intervals: 99},
		{name: "two in a hundred lost", readings: lossy(2, 100), intervals: 98, partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began, reads := time.Now(), 0
				var current reading
				var got []client.JobMetric
				metrics := &jobMetrics{
					usage: func(context.Context) (*wingwire.ProcessUsage, error) {
						current = tc.readings[reads]
						reads++
						return current.usage, current.read
					},
					record: func(_ context.Context, sample client.JobMetric) error {
						if sample.Kind == string(store.MetricInterval) && current.delivered != nil {
							return current.delivered
						}
						got = append(got, sample)
						return nil
					},
				}
				stop := metrics.start(t.Context())
				time.Sleep(time.Duration(len(tc.readings)-1)*wingd.DefaultSampleInterval + time.Second)
				synctest.Wait()
				stop()

				var want []client.JobMetric
				for i, reading := range tc.readings {
					if reading.usage != busy || reading.delivered != nil {
						continue
					}
					at := began.Add(time.Duration(i+1) * wingd.DefaultSampleInterval)
					if i == len(tc.readings)-1 {
						at = time.Now()
					}
					want = append(want, client.JobMetric{Kind: string(store.MetricInterval), TS: at, CPUMillicores: 1235, MemoryBytes: 2048})
				}
				if len(want) != tc.intervals {
					t.Fatalf("the case expects %d intervals but its readings give %d", tc.intervals, len(want))
				}
				if tc.partial {
					want = append(want, client.JobMetric{Kind: string(store.MetricPartial), TS: time.Now().Add(time.Nanosecond)})
				}
				if !reflect.DeepEqual(got, want) || reads != len(tc.readings) {
					t.Fatalf("recorded %+v from %d readings, want %+v from %d", got, reads, want, len(tc.readings))
				}
			})
		})
	}
}

func TestJobMetricsAbandonAnUnansweredSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var kinds []string
		posts := 0
		metrics := &jobMetrics{
			usage: func(context.Context) (*wingwire.ProcessUsage, error) {
				return &wingwire.ProcessUsage{CPUMeasured: true, MemoryMeasured: true}, nil
			},
			record: func(ctx context.Context, sample client.JobMetric) error {
				posts++
				if posts == 1 {
					<-ctx.Done()
					return context.Cause(ctx)
				}
				kinds = append(kinds, sample.Kind)
				return nil
			},
		}
		stop := metrics.start(t.Context())
		time.Sleep(3*wingd.DefaultSampleInterval + time.Second)
		synctest.Wait()
		recorded := len(kinds)
		stop()
		if recorded == 0 {
			t.Error("one unanswered sample ended sampling for the rest of the job")
		}
		if kinds[len(kinds)-1] != string(store.MetricPartial) {
			t.Errorf("recorded %q, want the lost sample marked at the end", kinds)
		}
	})
}

func TestJobMetricsBoundTheFinishedJobsWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		ran  time.Duration
	}{
		{"a sample in flight", wingd.DefaultSampleInterval + time.Second},
		{"no sample in flight", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				var finished time.Time
				metrics := &jobMetrics{
					usage: func(context.Context) (*wingwire.ProcessUsage, error) {
						return &wingwire.ProcessUsage{CPUMeasured: true, MemoryMeasured: true}, nil
					},
					record: func(ctx context.Context, _ client.JobMetric) error {
						<-ctx.Done()
						finished = time.Now()
						return context.Cause(ctx)
					},
				}
				stop := metrics.start(ctx)
				time.Sleep(tc.ran)
				synctest.Wait()
				cancel()
				ended := time.Now()
				stop()
				if waited := time.Since(ended); waited != 2*jobMetricsFinishTimeout {
					t.Errorf("a controller that never answers held the finished job for %v, want %v", waited, 2*jobMetricsFinishTimeout)
				}
				if !finished.Equal(time.Now()) {
					t.Errorf("the sampler was still sending when the job was released")
				}
			})
		})
	}
}

func TestHolderUsageIsTheJobsOwnReading(t *testing.T) {
	first, second := &wingwire.ProcessUsage{CurrentCPUCores: 1}, &wingwire.ProcessUsage{CurrentCPUCores: 2}
	state := wingwire.QueueState{Holders: []wingwire.Holder{{ParticipantID: "first", Usage: first}, {ParticipantID: "second", Usage: second}}}
	for participant, want := range map[string]*wingwire.ProcessUsage{"first": first, "second": second, "finished": nil} {
		if got := holderUsage(state, participant); got != want {
			t.Errorf("usage of %q = %+v, want %+v", participant, got, want)
		}
	}
}

func TestOnlyAJobsOwnProcessIsSampled(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := []string{exe, "-test.run=^TestProtocolSessionChild$", "--", "log_policy"}
	for _, tc := range []struct {
		name  string
		start func(*NativeProcesses, NodeInput) (ExecutorProcess, error)
		reads int
	}{
		{"job", func(p *NativeProcesses, input NodeInput) (ExecutorProcess, error) {
			return p.Start(t.Context(), input, ExecutorActivity{})
		}, 1},
		{"generator evaluation", func(p *NativeProcesses, input NodeInput) (ExecutorProcess, error) {
			return p.startEvaluation(t.Context(), EvaluationInput{
				processRevoke: input.processRevoke, Accepted: input.Accepted, NodeID: input.NodeID, Generation: int64(input.Generation), SpecHash: input.SpecHash, Entry: input.Entry, RouteBinding: input.RouteBinding,
			})
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			processes, lookup, spec, services := nativeProcessesFixture(t)
			reads := 0
			services.metrics = &jobMetrics{usage: func(context.Context) (*wingwire.ProcessUsage, error) {
				reads++
				return nil, nil
			}}
			input, state, _, _ := executorFixture(t)
			grant, err := processes.Delegate(t.Context(), lookup, spec, services)
			if err != nil {
				t.Fatal(err)
			}
			input.RouteBinding, input.processRevoke = grant.Binding, grant.Revoke
			input.Entry.Command = command
			processes.Session.Environments = sdkTestEnvironment(state)
			process, err := tc.start(processes, input)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(process.Close(), process.Cleanup(context.Background())); err != nil {
				t.Error(err)
			}
			if reads != tc.reads {
				t.Errorf("the process was sampled %d times, want %d", reads, tc.reads)
			}
		})
	}
}
