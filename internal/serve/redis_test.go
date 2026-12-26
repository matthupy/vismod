package serve

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/queue"
)

// TestNewQueueRedisDriver: the redis driver is what production runs. Boot
// must reach the server (Redis is the SPOF — an unreachable instance is a
// fatal operator error, not a per-job failure).
func TestNewQueueRedisDriver(t *testing.T) {
	mr := miniredis.RunT(t)
	c := scanConfig()
	c.Queue.Driver = "redis"
	c.Queue.Redis = config.RedisConfig{Addr: mr.Addr()}

	q, err := newQueue(c, testLogger())
	if err != nil {
		t.Fatalf("newQueue(redis): %v", err)
	}
	if _, ok := q.(*queue.Redisq); !ok {
		t.Fatalf("driver=redis built %T, want *queue.Redisq", q)
	}
	if dlqOf(q) == nil {
		t.Error("dlqOf returned nil for redisq; dead-letter depth would never be exported")
	}
	if activeOf(q) == nil {
		t.Error("activeOf returned nil for redisq; the UI worker count would be blank")
	}
	if statesOf(q) != nil {
		t.Error("statesOf must be nil for redisq: it has no local state view to report")
	}
	_ = q.Close(t.Context())
}

// TestNewQueueRedisUnreachableFailsBoot: silently starting with an
// unreachable Redis would accept jobs into a queue that cannot hold them.
func TestNewQueueRedisUnreachableFailsBoot(t *testing.T) {
	mr := miniredis.RunT(t)
	addr := mr.Addr()
	mr.Close() // nothing listening now

	c := scanConfig()
	c.Queue.Driver = "redis"
	c.Queue.Redis = config.RedisConfig{Addr: addr}

	if _, err := newQueue(c, testLogger()); err == nil {
		t.Fatal("an unreachable Redis must fail boot")
	}
}

// TestNewServerAddsRedisReadinessProbe: with the redis driver, /readyz has
// to track Redis health so an outage stops ingress routing instead of
// black-holing jobs.
func TestNewServerAddsRedisReadinessProbe(t *testing.T) {
	mr := miniredis.RunT(t)
	c := serveConfig(t)
	c.Queue.Driver = "redis"
	c.Queue.Redis = config.RedisConfig{Addr: mr.Addr()}

	s, err := newServer(c)
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	defer s.close()

	rec := httptest.NewRecorder()
	s.health.Readyz(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 200 {
		t.Fatalf("readyz = %d with a healthy Redis, want 200: %s", rec.Code, rec.Body)
	}

	mr.Close() // the outage
	rec = httptest.NewRecorder()
	s.health.Readyz(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 {
		t.Errorf("readyz = %d with Redis down, want 503; ingress would keep routing to a worker that cannot queue", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "redis") {
		t.Errorf("readyz does not name the failing probe: %s", rec.Body)
	}
}
