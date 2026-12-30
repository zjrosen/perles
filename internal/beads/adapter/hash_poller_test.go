package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/pubsub"
	"github.com/zjrosen/perles/internal/watcher"
)

// fakeHash is a settable database hash.
type fakeHash struct {
	mu    sync.Mutex
	hash  string
	err   error
	reads int
}

func (f *fakeHash) set(hash string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hash, f.err = hash, err
}

func (f *fakeHash) read(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.hash, f.err
}

func (f *fakeHash) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func noFallback(t *testing.T) func() (manifestWatcher, error) {
	return func() (manifestWatcher, error) {
		t.Error("the fallback watcher must not start")
		return nil, errors.New("unexpected")
	}
}

// afterPolls lets n poll intervals pass and returns how many events arrived.
func afterPolls(n int, events <-chan pubsub.Event[watcher.WatcherEvent]) int {
	time.Sleep(time.Duration(n) * hashPollInterval)
	synctest.Wait()
	return len(drain(events))
}

func drain(events <-chan pubsub.Event[watcher.WatcherEvent]) []watcher.WatcherEventType {
	var got []watcher.WatcherEventType
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return got
			}
			got = append(got, e.Payload.Type)
		default:
			return got
		}
	}
}

func TestHashPoller_PublishesOnlyChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeHash{hash: "a"}
		p := newHashPoller(f.read, noFallback(t))
		events := p.broker.Subscribe(t.Context())
		p.start()
		p.start()
		require.Equal(t, 1, f.count(), "the baseline is read once, before start returns")

		require.Zero(t, afterPolls(5, events), "an unchanged hash is no change")
		require.Equal(t, 6, f.count(), "one loop, one read per interval")

		f.set("b", nil)
		require.Equal(t, 1, afterPolls(3, events), "one event per change")

		f.set("a", nil)
		require.Equal(t, 1, afterPolls(1, events), "going back is a change too")
		require.NoError(t, p.stop())
	})
}

func TestHashPoller_ReportsChangeAfterOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeHash{hash: "a"}
		p := newHashPoller(f.read, noFallback(t))
		events := p.broker.Subscribe(t.Context())
		p.start()

		// Once the hash was readable, even a server error is an outage.
		f.set("", &mysql.MySQLError{Number: 1105, Message: "boom"})
		require.Zero(t, afterPolls(3, events))
		f.set("a", nil)
		require.Zero(t, afterPolls(2, events), "nothing changed during the outage")

		f.set("", errors.New("connection refused"))
		require.Zero(t, afterPolls(3, events))
		f.set("b", nil)
		require.Equal(t, 1, afterPolls(2, events))
		require.NoError(t, p.stop())
	})
}

func TestHashPoller_UnknownBaselineIsAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeHash{err: errors.New("i/o timeout")}
		p := newHashPoller(f.read, noFallback(t))
		events := p.broker.Subscribe(t.Context())
		p.start()

		require.Zero(t, afterPolls(2, events))
		f.set("a", nil)
		require.Equal(t, 1, afterPolls(3, events))
		require.NoError(t, p.stop())
	})
}

func TestHashPoller_StopEndsPollingAndClosesBroker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeHash{hash: "a"}
		p := newHashPoller(f.read, noFallback(t))
		events := p.broker.Subscribe(t.Context())
		p.start()
		require.NoError(t, p.stop())
		require.NoError(t, p.stop(), "stop is idempotent")

		_, open := <-events
		require.False(t, open)
		reads := f.count()
		p.start()
		time.Sleep(5 * hashPollInterval)
		require.Equal(t, reads, f.count(), "no reads after stop")
	})
}

// TestHashPoller_FallsBackToLastTouched: a server without the hash function
// gets the real sentinel watcher.
func TestHashPoller_FallsBackToLastTouched(t *testing.T) {
	beadsDir := t.TempDir()
	f := &fakeHash{err: &mysql.MySQLError{Number: 1305, Message: "function dolt_hashof_db does not exist"}}
	p := newHashPoller(f.read, func() (manifestWatcher, error) {
		return watchLastTouched(filepath.Join(beadsDir, "dolt"))
	})
	events := p.broker.Subscribe(t.Context())
	p.start()

	require.NoError(t, os.WriteFile(filepath.Join(beadsDir, "last-touched"), []byte("x-1"), 0o600))
	select {
	case e := <-events:
		require.Equal(t, watcher.DBChanged, e.Payload.Type)
	case <-time.After(10 * time.Second):
		t.Fatal("no event from the sentinel watcher")
	}
	require.Equal(t, 1, f.count(), "a refused hash query is not repeated")
	require.NoError(t, p.stop())
}

func TestHashPoller_FallbackFailureIsNotFatal(t *testing.T) {
	f := &fakeHash{err: &mysql.MySQLError{Number: 1305}}
	p := newHashPoller(f.read, func() (manifestWatcher, error) { return nil, errors.New("no inotify") })
	p.start()
	require.NoError(t, p.stop())
}
