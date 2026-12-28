package nodehost

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// safety: a finished job waits at most this long for its last readings and as long again for its marker, so a
// controller that never answers holds the job's completion for two seconds.
const jobMetricsFinishTimeout = time.Second

// safety: a job that loses more than this share of readings is marked incomplete; sparse losses preserve
// useful capacity measurements without hiding sustained telemetry outages.
const maxSampleLossPercent = 1

type jobMetrics struct {
	run, job string

	usage  func(context.Context) (*wingwire.ProcessUsage, error)
	record func(context.Context, client.JobMetric) error

	measured        bool
	attempted, lost int
}

func (m *jobMetrics) start(ctx context.Context) (stop func()) {
	ctx = context.WithoutCancel(ctx)
	sampling, cancel := context.WithCancel(ctx)
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		m.sampleUntil(sampling, ended)
		m.sample(sampling)
		m.markLoss(ctx)
	}()
	return func() {
		bound := time.AfterFunc(jobMetricsFinishTimeout, cancel)
		close(ended)
		<-done
		bound.Stop()
		cancel()
	}
}

func (m *jobMetrics) sampleUntil(ctx context.Context, ended <-chan struct{}) {
	// perf: the daemon's reading changes only this often, so a faster poll would store it twice.
	ticker := time.NewTicker(wingd.DefaultSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ended:
			return
		case <-ticker.C:
			m.sample(ctx)
		}
	}
}

func (m *jobMetrics) sample(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, wingd.DefaultSampleInterval)
	defer cancel()
	usage, err := m.usage(ctx)
	unmeasured := err == nil && (usage == nil || !usage.CPUMeasured || !usage.MemoryMeasured)
	if unmeasured && !m.measured {
		return
	}
	m.attempted++
	if unmeasured {
		m.lost++
		return
	}
	if err == nil {
		m.measured = true
		err = m.record(ctx, client.JobMetric{
			Kind: string(store.MetricInterval), TS: time.Now(),
			CPUMillicores: int64(math.Round(usage.CurrentCPUCores * 1000)), MemoryBytes: int64(usage.CurrentMemoryBytes),
		})
	}
	if err != nil {
		// safety: a sample is advisory, so losing one must not fail the job; the count decides the job's marker.
		m.lost++
		slog.DebugContext(ctx, "job resource sample not recorded", "run", m.run, "job", m.job, "err", err)
	}
}

func (m *jobMetrics) markLoss(ctx context.Context) {
	if m.lost*100 <= m.attempted*maxSampleLossPercent {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, jobMetricsFinishTimeout)
	defer cancel()
	// safety: the store refuses two different samples at one timestamp.
	at := time.Now().Add(time.Nanosecond)
	if err := m.record(ctx, client.JobMetric{Kind: string(store.MetricPartial), TS: at}); err != nil {
		slog.DebugContext(ctx, "job resource sample loss not marked", "run", m.run, "job", m.job, "lost", m.lost, "attempted", m.attempted, "err", err)
	}
}

func holderUsage(state wingwire.QueueState, participant string) *wingwire.ProcessUsage {
	for _, holder := range state.Holders {
		if holder.ParticipantID == participant {
			return holder.Usage
		}
	}
	return nil
}
