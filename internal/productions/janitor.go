package productions

import (
	"context"
	"log"
	"strings"
	"time"
)

// DefaultJanitorInterval is how often the API retries outstanding deletion
// tasks in the background (DELETION_JANITOR_INTERVAL).
const DefaultJanitorInterval = 5 * time.Minute

const (
	defaultJanitorBatch         = 100
	defaultJanitorObjectTimeout = 30 * time.Second
)

// deletablePrefixes are the only key spaces a deletion task may remove:
// detached source objects and browser upload targets (source, cover and
// SoundFont uploads). Everything else (final package objects under packages/,
// cover assets under productions/, stored SoundFonts) is immutable or live
// and is never deleted by a task, whatever the task says.
var deletablePrefixes = []string{"sources/", "cover-uploads/", "soundfonts/uploads/"}

func deletableKey(key string) bool {
	for _, p := range deletablePrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// JanitorOptions bound one sweep and the background loop.
type JanitorOptions struct {
	// Interval between background sweeps (default DefaultJanitorInterval).
	Interval time.Duration
	// Batch is the most tasks one sweep attempts (default 100); the least
	// attempted, oldest tasks go first, so a few permanently failing keys
	// cannot starve the rest.
	Batch int
	// ObjectTimeout bounds each storage delete (default 30 s).
	ObjectTimeout time.Duration
	// Scope, when set, limits the sweep to keys under these prefixes (tests).
	Scope []string
}

func (o JanitorOptions) withDefaults() JanitorOptions {
	if o.Interval <= 0 {
		o.Interval = DefaultJanitorInterval
	}
	if o.Batch <= 0 {
		o.Batch = defaultJanitorBatch
	}
	if o.ObjectTimeout <= 0 {
		o.ObjectTimeout = defaultJanitorObjectTimeout
	}
	return o
}

// SweepResult counts what one sweep did with each task it looked at.
type SweepResult struct {
	Deleted int // object deleted (or already gone) and task removed
	Failed  int // storage delete failed; attempt and error recorded
	Dropped int // the key is live again (source/asset/SoundFont); task removed, object kept
	Refused int // the key is outside the deletable prefixes; task kept with an error, object kept
	Skipped int // locked by a concurrent request; left for the next sweep
}

// SweepDeletions retries up to Batch outstanding deletion tasks of every kind.
// Each task is processed under its row lock (SKIP LOCKED: a task a request is
// processing is left alone) with the liveness guard of ProcessDeletion, and
// a failure keeps the task with attempts+1 and the error.
func (s *Service) SweepDeletions(ctx context.Context, opts JanitorOptions) (SweepResult, error) {
	opts = opts.withDefaults()
	ids, err := s.repo.deletionCandidates(ctx, opts.Batch, opts.Scope)
	if err != nil {
		return SweepResult{}, err
	}
	var res SweepResult
	del := func(ctx context.Context, key string) error {
		ctx, cancel := context.WithTimeout(ctx, opts.ObjectTimeout)
		defer cancel()
		return s.store.Delete(ctx, key)
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		outcome, err := s.repo.processDeletion(ctx, id, del, true)
		if err != nil {
			return res, err
		}
		switch outcome {
		case deletionDone:
			res.Deleted++
		case deletionFailed:
			res.Failed++
		case deletionDropped:
			res.Dropped++
		case deletionRefused:
			res.Refused++
		case deletionSkipped:
			res.Skipped++
		}
	}
	return res, nil
}

// RunDeletionJanitor sweeps deletion tasks and deleted productions' purges
// immediately and then every Interval until ctx ends.
func (s *Service) RunDeletionJanitor(ctx context.Context, opts JanitorOptions) {
	opts = opts.withDefaults()
	t := time.NewTicker(opts.Interval)
	defer t.Stop()
	for {
		res, err := s.SweepDeletions(ctx, opts)
		if err != nil && ctx.Err() == nil {
			log.Printf("productions: deletion janitor: %v", err)
		}
		if res.Deleted+res.Failed+res.Dropped+res.Refused > 0 {
			log.Printf("productions: deletion janitor: deleted %d, failed %d, dropped %d, refused %d, skipped %d",
				res.Deleted, res.Failed, res.Dropped, res.Refused, res.Skipped)
		}
		pres, err := s.SweepPurges(ctx, opts)
		if err != nil && ctx.Err() == nil {
			log.Printf("productions: production purge: %v", err)
		}
		if pres.Done+pres.Failed+pres.Dropped > 0 {
			log.Printf("productions: production purge: done %d, waiting %d, failed %d, dropped %d, skipped %d",
				pres.Done, pres.Waiting, pres.Failed, pres.Dropped, pres.Skipped)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
