package serve

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vismod/vismod/internal/config"
	"github.com/vismod/vismod/internal/fetch"
	"github.com/vismod/vismod/internal/jobspec"
	"github.com/vismod/vismod/internal/observe"
	"github.com/vismod/vismod/internal/queue"
	"github.com/vismod/vismod/pkg/moderation"
)

// intakeSwitch is the operator pause/resume control (the UI's whole
// "manage workers" surface, by design).
type intakeSwitch struct{ paused atomic.Bool }

func (s *intakeSwitch) PauseIntake()       { s.paused.Store(true) }
func (s *intakeSwitch) ResumeIntake()      { s.paused.Store(false) }
func (s *intakeSwitch) IntakePaused() bool { return s.paused.Load() }

// intakeRequest is the POST /jobs body: a Source plus an optional list
// of extraction workflows for video inputs (any number; frames are the
// union). Workflow names must exist in the validated config set.
type intakeRequest struct {
	Kind      string   `json:"kind"`
	Ref       string   `json:"ref"`
	MediaType string   `json:"media_type"`
	Workflows []string `json:"workflows,omitempty"`
	// DedupThreshold overrides frames.dedup for this job: omitted
	// inherits the config; 0..64 enables dedup at that Hamming distance;
	// -1 disables it for this job.
	DedupThreshold *int `json:"dedup_threshold,omitempty"`
	// Metadata is opaque caller JSON echoed back on the result envelope.
	// vismod never interprets it. Must be a JSON object, at most
	// queue.MaxMetadataBytes once compacted.
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// validateURLIntake is the intake-side half of url validation. The
// execution-side half runs in the fetcher, because a job can also arrive
// straight onto the redis queue without passing through here.
func validateURLIntake(cfg config.Config, rawRef string) error {
	if _, err := fetch.ValidateURL(rawRef,
		hostSet(cfg.Source.URL.AllowHosts),
		hostSet(cfg.Source.URL.AllowPrivateHosts)); err != nil {
		return err
	}
	return nil
}

func hostSet(hosts []string) map[string]bool {
	m := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		m[strings.ToLower(strings.TrimSpace(h))] = true
	}
	return m
}

// intakeOption configures an optional surface on the intake mux.
//
// It is a variadic option rather than a sixth parameter so that adding
// the read side did not change serveIntake's signature: every existing
// caller and every existing intake test still describes the write path
// exactly as it did before, which is what makes "POST /jobs is
// unchanged" a fact rather than a claim.
type intakeOption func(*intakeOptions)

type intakeOptions struct{ results *resultStore }

// withResultStore attaches the read side's store. A nil store leaves the
// mux write-only, so this is safe to call unconditionally.
func withResultStore(s *resultStore) intakeOption {
	return func(o *intakeOptions) { o.results = s }
}

// serveIntake exposes the dev/demo HTTP intake: POST /jobs with a JSON
// body, plus the opt-in read side (GET /jobs/{id}, POST /jobs/status)
// when intake.result_api is enabled. Rejections are retryable signals
// (503 + Retry-After), never silent drops. Payloads carry file refs only,
// never media bytes.
func serveIntake(cfg config.Config, q queue.Queue, bp *observe.Backpressure, sw *intakeSwitch, log *slog.Logger, opts ...intakeOption) *http.Server {
	addr := cfg.IntakeAddr
	if addr == "" {
		return nil
	}
	var o intakeOptions
	for _, opt := range opts {
		opt(&o)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /jobs", func(w http.ResponseWriter, r *http.Request) {
		if !bp.Ready() {
			w.Header().Set("Retry-After", "30")
			http.Error(w, "intake paused: sustained provider failure (backpressure)", http.StatusServiceUnavailable)
			return
		}
		if sw != nil && sw.IntakePaused() {
			w.Header().Set("Retry-After", "30")
			http.Error(w, "intake paused by operator", http.StatusServiceUnavailable)
			return
		}
		var req intakeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Ref == "" {
			http.Error(w, `bad request: ref is required — {"kind":"file|url","ref":"<abs path|https url>","media_type":"image|video","workflows":["name",...]} (workflows optional)`, http.StatusBadRequest)
			return
		}
		switch req.Kind {
		case "file":
		case "url":
			if err := validateURLIntake(cfg, req.Ref); err != nil {
				// err is built from the REDACTED url — never echo a query
				// string back to the caller or into the access log.
				http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
		default:
			http.Error(w, `bad request: kind must be "file" or "url"`, http.StatusBadRequest)
			return
		}
		if req.MediaType == "" {
			// For a url, infer from the redacted path: a query string can
			// carry an extension that is not the asset's.
			ref := req.Ref
			if req.Kind == "url" {
				ref, _ = fetch.Redact(ref)
			}
			req.MediaType = jobspec.MediaTypeFor(ref)
		}
		overrides, err := jobspec.Overrides{
			Workflows:      req.Workflows,
			DedupThreshold: req.DedupThreshold,
			Metadata:       req.Metadata,
		}.Validate(cfg)
		if err != nil {
			http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		ref := req.Ref
		if req.Kind == "file" {
			abs, err := filepath.Abs(req.Ref)
			if err != nil {
				http.Error(w, "bad path", http.StatusBadRequest)
				return
			}
			ref = abs
		}
		j := queue.Job{
			ID:             queue.JobID(fmt.Sprintf("job-%d", time.Now().UnixNano())),
			Source:         moderation.Source{Kind: req.Kind, Ref: ref, MediaType: req.MediaType},
			Workflows:      overrides.Workflows,
			DedupThreshold: overrides.DedupThreshold,
			Metadata:       overrides.Metadata,
			SubmittedAt:    time.Now().UTC(),
		}
		id, err := q.Enqueue(r.Context(), j)
		// Identity comparison, not errors.Is: these are the queue's own
		// sentinels returned unwrapped, and matching a wrapped variant
		// would change which rejections get a Retry-After.
		switch err {
		case nil:
			// Recorded AFTER the enqueue succeeded, so a rejected job
			// never leaves a phantom record behind. A worker may already
			// have finished this job by now; resultStore.record refuses
			// transitions that would walk a job backwards, so this cannot
			// overwrite a state that has moved on.
			o.results.record(jobStatus{JobID: id, State: stateQueued})
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]string{"job_id": string(id)})
		case queue.ErrDeadLetterFull, queue.ErrQueueFull:
			w.Header().Set("Retry-After", "30")
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case queue.ErrQueueClosed:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	// The read side joins THIS mux — one listener, one address, one
	// thing for an operator to firewall. resultAPIRoutes returns nil
	// when the API is off, so the disabled shape registers nothing and
	// both routes 404 from the mux itself.
	for _, rt := range resultAPIRoutes(cfg.Intake.ResultAPI, o.results) {
		mux.HandleFunc(rt.pattern, rt.handler)
	}
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("intake server failed", "addr", addr, "err", err)
		}
	}()
	return srv
}
