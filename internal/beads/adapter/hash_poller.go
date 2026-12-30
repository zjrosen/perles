package adapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/zjrosen/perles/internal/log"
	"github.com/zjrosen/perles/internal/pubsub"
	"github.com/zjrosen/perles/internal/watcher"
)

const (
	// hashPollInterval is how often server mode asks the Dolt server for the
	// database hash. It also bounds how often sustained writes reload the
	// board, so there is no separate debounce.
	hashPollInterval = time.Second

	// hashPollTimeout bounds one hash query. The first one runs while the app
	// starts.
	hashPollTimeout = 2 * time.Second
)

// hashPoller detects changes of a server-mode database by polling its content
// hash, and publishes watcher.DBChanged when the hash differs from the last
// one seen. Unlike bd's .beads/last-touched sentinel, the hash changes with
// every write (bd rewrites the sentinel for neither dependency, label, reopen
// nor delete commands), whoever makes it and from whichever machine, and
// never with a read.
//
// A server that refuses the first hash query gets the sentinel watcher
// instead. Once a query has succeeded, failures are taken as an outage, and
// polling goes on: a change made meanwhile is reported when the server is
// back.
type hashPoller struct {
	// hash returns the database's current content hash.
	hash func(context.Context) (string, error)
	// newFallback creates and starts the sentinel watcher.
	newFallback func() (manifestWatcher, error)

	broker *pubsub.Broker[watcher.WatcherEvent]
	ctx    context.Context
	cancel context.CancelFunc
	loops  sync.WaitGroup

	mu       sync.Mutex // guards the fields below
	started  bool
	stopped  bool
	fallback manifestWatcher
}

func newHashPoller(hash func(context.Context) (string, error), newFallback func() (manifestWatcher, error)) *hashPoller {
	ctx, cancel := context.WithCancel(context.Background())
	return &hashPoller{
		hash:        hash,
		newFallback: newFallback,
		broker:      pubsub.NewBroker[watcher.WatcherEvent](),
		ctx:         ctx,
		cancel:      cancel,
	}
}

// start begins polling, once. It reads the first hash before it returns, so a
// change made after the caller's first queries is not mistaken for the
// baseline. After stop it does nothing.
func (p *hashPoller) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started || p.stopped {
		return
	}
	p.started = true

	last, err := p.read()
	if _, refused := errors.AsType[*mysql.MySQLError](err); refused {
		log.Warn(log.CatBeads, "The Dolt server refused the database hash query; watching .beads/last-touched instead", "error", err)
		p.startFallback()
		return
	}
	if err != nil {
		log.Warn(log.CatBeads, "Reading the database hash failed; retrying", "error", err)
	}
	p.loops.Go(func() { p.poll(last, err != nil) })
}

// poll publishes DBChanged whenever the hash differs from last, until stop.
// An empty last (no hash read yet) makes the first hash read a change, since
// what the board loaded before it is unknown. failing is whether the previous
// read failed; only the first failure of an outage is logged.
func (p *hashPoller) poll(last string, failing bool) {
	ticker := time.NewTicker(hashPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
		}

		hash, err := p.read()
		if err != nil {
			if !failing && p.ctx.Err() == nil {
				log.Warn(log.CatBeads, "Reading the database hash failed; retrying", "error", err)
			}
			failing = true
			continue
		}
		if failing {
			log.Info(log.CatBeads, "Reading the database hash works again")
			failing = false
		}
		if hash == last {
			continue
		}
		last = hash
		log.Debug(log.CatBeads, "Database hash changed, triggering refresh", "hash", hash)
		p.broker.Publish(pubsub.UpdatedEvent, watcher.WatcherEvent{Type: watcher.DBChanged})
	}
}

func (p *hashPoller) read() (string, error) {
	ctx, cancel := context.WithTimeout(p.ctx, hashPollTimeout)
	defer cancel()
	return p.hash(ctx)
}

// startFallback forwards the sentinel watcher's events. The caller holds p.mu.
func (p *hashPoller) startFallback() {
	w, err := p.newFallback()
	if err != nil {
		log.Warn(log.CatBeads, "Watching .beads/last-touched failed; changes made outside perles need a manual refresh", "error", err)
		return
	}
	p.fallback = w
	events := w.Broker().Subscribe(p.ctx)
	p.loops.Go(func() {
		for event := range events {
			p.broker.Publish(event.Type, event.Payload)
		}
	})
}

// stop ends polling, waits for it and closes the broker. It is idempotent.
func (p *hashPoller) stop() error {
	p.cancel() // first, so that a start waiting for its hash query lets go of mu
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return nil
	}
	p.stopped = true

	var err error
	if p.fallback != nil {
		if stopErr := p.fallback.Stop(); stopErr != nil {
			err = fmt.Errorf("stopping the last-touched watcher: %w", stopErr)
		}
	}
	p.loops.Wait()
	p.broker.Close()
	return err
}

// readDatabaseHash returns the hash of db's working set, uncommitted changes
// and dolt-ignored tables (wisps) included.
func readDatabaseHash(ctx context.Context, db *sql.DB) (string, error) {
	var hash string
	if err := db.QueryRowContext(ctx, "SELECT dolt_hashof_db()").Scan(&hash); err != nil {
		return "", fmt.Errorf("reading the database hash: %w", err)
	}
	return hash, nil
}

// watchLastTouched creates and starts a watcher on bd's .beads/last-touched
// sentinel. dbPath is the workspace's .beads/dolt directory.
func watchLastTouched(dbPath string) (manifestWatcher, error) {
	cfg := doltWatcherConfig()
	w, err := watcher.New(watcher.Config{
		DBPath:        dbPath,
		RelevantFiles: cfg.RelevantFiles,
		DebounceDur:   cfg.DebounceDuration,
	})
	if err != nil {
		return nil, err
	}
	if err := w.Start(); err != nil {
		return nil, errors.Join(err, w.Stop())
	}
	return w, nil
}
