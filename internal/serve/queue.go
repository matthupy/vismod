package serve

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/observe"
	"github.com/vismod/vismod/internal/queue"
)

func newQueue(cfg config.Config, log *slog.Logger) (queue.Queue, error) {
	qc := queue.QueueConfig{
		Workers:       cfg.Queue.Workers,
		Buffer:        cfg.Queue.Buffer,
		MaxRetries:    cfg.Queue.MaxRetries,
		RetryBackoff:  cfg.Queue.RetryBackoff,
		DrainTimeout:  cfg.Queue.DrainTimeout,
		JobTimeout:    cfg.Queue.JobTimeout,
		DeadLetterMax: cfg.Queue.DeadLetterMax,
	}
	switch cfg.Queue.Driver {
	case "memory":
		return queue.NewMemq(qc, log), nil
	case "redis":
		rdb := redis.NewClient(&redis.Options{
			Addr:     cfg.Queue.Redis.Addr,
			Password: config.Secret()("queue.redis.password"), // env-only
			DB:       cfg.Queue.Redis.DB,
		})
		q := queue.NewRedisq(qc, rdb, "vismod", log)
		// Boot validation (§F.2): Redis is the SPOF — an unreachable
		// instance is a fatal operator error, not a per-job failure.
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := q.Ping(pctx); err != nil {
			_ = rdb.Close()
			return nil, fmt.Errorf("queue.driver=redis: cannot reach %s: %w", cfg.Queue.Redis.Addr, err)
		}
		return q, nil
	default:
		return nil, fmt.Errorf("unknown queue.driver %q", cfg.Queue.Driver)
	}
}

// processingDepther is implemented by drivers that hold claimed-but-unacked
// work outside the pending queue. Only redisq does: memq's in-flight jobs
// live in a channel and die with the process.
type processingDepther interface {
	ProcessingDepth(ctx context.Context) (int, error)
}

// publishDepthGauges samples the queue's depths onto the metrics.
//
// A failed sample leaves the previous value in place rather than writing a
// zero: a Redis blip that reported 0 would look identical to an empty queue
// and could talk the autoscaler into scaling down mid-backlog.
func publishDepthGauges(ctx context.Context, q queue.Queue, metrics *observe.Metrics) {
	if d, err := q.QueueDepth(ctx); err == nil {
		metrics.QueueDepth.Set(float64(d))
	}
	// In-flight work is not part of the autoscaling signal, so without its
	// own gauge a job parked in processing (a failed dead-letter write
	// leaves one there) is invisible: the depth graph reads zero and the
	// autoscaler scales down on top of it.
	if p, ok := q.(processingDepther); ok {
		if d, err := p.ProcessingDepth(ctx); err == nil {
			metrics.ProcessingDepth.Set(float64(d))
		}
	}
	if dlq := dlqOf(q); dlq != nil {
		if d, err := dlq.Depth(ctx); err == nil {
			metrics.DeadletterDepth.Set(float64(d))
		}
	}
}

func dlqOf(q queue.Queue) queue.DeadLetterSink {
	switch d := q.(type) {
	case *queue.Memq:
		return d.DLQ()
	case *queue.Redisq:
		return d.DLQ()
	}
	return nil
}

func statesOf(q queue.Queue) func() map[queue.JobID]string {
	if m, ok := q.(*queue.Memq); ok {
		return m.States
	}
	return nil
}

func activeOf(q queue.Queue) func() int {
	switch d := q.(type) {
	case *queue.Memq:
		return d.ActiveWorkers
	case *queue.Redisq:
		return d.ActiveWorkers
	}
	return nil
}
