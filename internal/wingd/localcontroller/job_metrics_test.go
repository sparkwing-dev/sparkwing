//go:build unix

package localcontroller

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

const measuredJobRelease = "burn-until="

func measuredJobPlan() nodewire.PlanDoc {
	return nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "burn", Inline: true, Steps: []nodewire.StepSpec{{ID: "run"}}}}}
}

type idleHost struct{ sampled chan struct{} }

// Sample follows the daemon's reading of its jobs, so each call announces a fresh one.
func (h idleHost) Sample() (wingd.HostStat, error) {
	select {
	case h.sampled <- struct{}{}:
	default:
	}
	return wingd.HostStat{TotalCores: 8, TotalMemoryBytes: 8 << 30, FreeMemoryBytes: 8 << 30, LoadMeasured: true, MemoryMeasured: true}, nil
}

func startMachineDaemon(t *testing.T) (nodehost.Admitter, <-chan struct{}) {
	t.Helper()
	// safety: a socket path under t.TempDir can exceed the platform's length limit.
	home, err := os.MkdirTemp("", "jm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	state, err := store.Open(t.Context(), filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := state.Close(); err != nil {
			t.Error(err)
		}
	})
	sampled := make(chan struct{}, 1)
	daemon, err := wingd.New(wingd.Config{Home: home, Version: "v1.0.0", Sampler: idleHost{sampled}, AdmissionStore: state, SampleInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan error, 1)
	go func() { exited <- daemon.Run(ctx) }()
	select {
	case <-daemon.Ready():
	case err := <-exited:
		cancel()
		t.Fatalf("daemon exited before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-exited; err != nil {
			t.Error(err)
		}
	})
	return nodehost.MachineAdmission(home, "v1.0.0").Daemon, sampled
}

func awaitMeasuredJob(ctx context.Context, admitter nodehost.Admitter, sampled <-chan struct{}, running *atomic.Bool) error {
	machine := admitter.(interface {
		QueueState(context.Context) (wingwire.QueueState, error)
	})
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-sampled:
		}
		// safety: until the job's process is registered, the daemon reports its host's usage for this holder.
		if !running.Load() {
			continue
		}
		state, err := machine.QueueState(ctx)
		if err != nil {
			return err
		}
		for _, holder := range state.Holders {
			if usage := holder.Usage; usage != nil && usage.CPUMeasured && usage.CurrentCPUCores > 0 && usage.CurrentMemoryBytes > 0 {
				return nil
			}
		}
	}
}

func TestLocalJobResourceSamples(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 2.8s of real work; the fast class runs under -short")
	}
	for _, tc := range []struct {
		name    string
		answers bool
	}{
		{name: "a job the daemon measured is sampled and profiled", answers: true},
		{name: "a controller that never answers a sample leaves the job successful"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := filepath.Join(t.TempDir(), "release")
			var running, sent atomic.Bool
			admitter, sampled := startMachineDaemon(t)
			award := newLocalAward(t, measuredJobPlan(), admitter, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/steps/start") {
						running.Store(true)
					}
					if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/metrics") {
						next.ServeHTTP(w, r)
						return
					}
					sent.Store(true)
					if !tc.answers {
						// safety: the server notices the host hanging up only once the body is read.
						if _, err := io.Copy(io.Discard, r.Body); err != nil {
							t.Error(err)
						}
						<-r.Context().Done()
						return
					}
					answer := httptest.NewRecorder()
					next.ServeHTTP(answer, r)
					w.WriteHeader(answer.Code)
					if answer.Code != http.StatusNoContent {
						t.Errorf("sample refused: %d %s", answer.Code, answer.Body)
					}
				})
			})
			award.adoptLikeTheRunner(nil)
			award.arguments = []string{measuredJobRelease + release}
			// safety: the job burns CPU until it is released, so this bound ends it under a daemon that never measures it.
			bound, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			measured := make(chan error, 1)
			go func() {
				err := awaitMeasuredJob(bound, admitter, sampled, &running)
				measured <- errors.Join(err, os.WriteFile(release, nil, 0o600))
			}()
			completion, runErr := award.run(t.Context(), t)
			cancel()
			if err := <-measured; err != nil {
				t.Errorf("the daemon never measured the job: %v", err)
			}

			var failure []byte
			if err := award.db.QueryRowContext(t.Context(), "SELECT failure_json FROM nodes WHERE run_id='"+award.admitted.RunID+"' AND node_id='burn'").Scan(&failure); err != nil {
				t.Fatal(err)
			}
			tenant := award.binding.Tenant
			samples, err := tenant.ListNodeMetrics(t.Context(), award.admitted.RunID, "burn")
			if err != nil {
				t.Fatal(err)
			}
			if tc.answers && (len(samples) == 0 || samples[0].Kind != store.MetricInterval || samples[0].CPUMillicores == 0 || samples[0].MemoryBytes == 0) {
				t.Fatalf("job that spent CPU stored samples %+v, want an interval sample with CPU and memory (run %+v: %v; job failure %s)", samples, completion, runErr, failure)
			}
			if !tc.answers && len(samples) != 0 {
				t.Fatalf("unanswered samples were stored: %+v", samples)
			}
			if !sent.Load() {
				t.Fatal("the finished job's host sent no sample")
			}
			if runErr != nil || completion.Outcome != string(runstate.RunSuccess) {
				t.Fatalf("run finished %+v: %v; job failure %s", completion, runErr, failure)
			}
			if err := controller.New(award.binding.Store, nil).WithEngineController(award.binding.Controller).ReconcileRunEffects(t.Context()); err != nil {
				t.Fatal(err)
			}
			profile, err := tenant.GetPipelineProfile(t.Context(), "awards", "burn")
			if err != nil {
				t.Fatal(err)
			}
			if tc.answers && (profile == nil || !profile.CPUMeasured || profile.SampleCount != 1 || profile.PeakCores == 0 || profile.PeakMemoryBytes == 0) {
				t.Fatalf("learned profile = %+v, want one CPU-measured observation of the job", profile)
			}
			if !tc.answers && profile != nil {
				t.Fatalf("learned profile %+v from a job with no samples", profile)
			}
		})
	}
}
