/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package member

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// observed is the start time of the Observer tests.
var observed = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// at returns the time s seconds after observed.
func at(s int) time.Time { return observed.Add(time.Duration(s) * time.Second) }

// leases returns copies of ls, as one read of the Leases gives them.
func leases(ls ...*coordinationv1.Lease) []coordinationv1.Lease {
	out := make([]coordinationv1.Lease, len(ls))
	for i, l := range ls {
		out[i] = *l.DeepCopy()
	}
	return out
}

func renewed(l *coordinationv1.Lease, renew time.Time) *coordinationv1.Lease {
	l = l.DeepCopy()
	mt := metav1.NewMicroTime(renew)
	l.Spec.RenewTime = &mt
	return l
}

func heldBy(l *coordinationv1.Lease, holder string) *coordinationv1.Lease {
	l = l.DeepCopy()
	l.Spec.HolderIdentity = &holder
	return l
}

// observeEvery has o observe ls every 2 s from second from to second to,
// both included.
func observeEvery(o *Observer, from, to int, ls ...*coordinationv1.Lease) {
	for s := from; s <= to; s += 2 {
		o.Observe(at(s), leases(ls...))
	}
}

func TestObserver(t *testing.T) {
	worker2 := otherLease("main", "worker-2", "main-gateway-b", observed)

	t.Run("dead after the duration without change, alive after a renewal", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		for s := 0; s <= 8; s += 2 {
			o.Observe(at(s), leases(worker2))
			assert.Empty(t, o.Dead(), "at %d s", s)
			assert.True(t, o.Alive("worker-2"), "at %d s", s)
		}
		o.Observe(at(10), leases(worker2))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
		assert.False(t, o.Alive("worker-2"))

		o.Observe(at(12), leases(renewed(worker2, at(11))))
		assert.Empty(t, o.Dead())
		assert.True(t, o.Alive("worker-2"))
	})

	t.Run("a node without a Lease is not alive", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		assert.False(t, o.Alive("worker-2"), "before the first read")
		o.Observe(at(0), leases(worker2))
		assert.False(t, o.Alive("worker-3"))
	})

	t.Run("a duration of 0 s or less takes the observer's", func(t *testing.T) {
		for _, seconds := range []int32{0, -5} {
			l := worker2.DeepCopy()
			l.Spec.LeaseDurationSeconds = &seconds
			o := NewObserver(10 * time.Second)
			observeEvery(o, 0, 8, l)
			assert.Empty(t, o.Dead(), "duration %d s", seconds)
			o.Observe(at(10), leases(l))
			assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead(), "duration %d s", seconds)
		}
	})

	t.Run("the Lease's own duration counts", func(t *testing.T) {
		l := worker2.DeepCopy()
		l.Spec.LeaseDurationSeconds = new(int32(4))
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 2, l)
		assert.Empty(t, o.Dead())
		o.Observe(at(4), leases(l))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
	})

	t.Run("judges by its own clock", func(t *testing.T) {
		past := otherLease("main", "past", "h", observed.Add(-time.Hour))
		ahead := otherLease("main", "ahead", "h", observed.Add(time.Hour))
		o := NewObserver(10 * time.Second)
		for s := 0; s <= 14; s += 2 {
			o.Observe(at(s), leases(renewed(past, at(s).Add(-time.Hour)), ahead))
		}
		assert.Equal(t, []Member{{Node: "ahead", Holder: "h"}}, o.Dead())
		assert.True(t, o.Alive("past"))
	})

	t.Run("a lapse of more than half the duration starts the count again", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		o.Observe(at(0), leases(worker2))
		// No read from 0 s to 6 s: more than 5 s.
		observeEvery(o, 6, 14, worker2)
		assert.Empty(t, o.Dead(), "counted from 6 s")
		o.Observe(at(16), leases(worker2))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
	})

	t.Run("a lapse of half the duration is none", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		o.Observe(at(0), leases(worker2))
		o.Observe(at(5), leases(worker2))
		o.Observe(at(10), leases(worker2))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
	})

	t.Run("a new holder with the same renewTime keeps the member alive", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 6, worker2)
		taken := heldBy(worker2, "main-gateway-new")
		observeEvery(o, 8, 16, taken)
		assert.Empty(t, o.Dead(), "the holder changed at 8 s")
		o.Observe(at(18), leases(taken))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-new"}}, o.Dead())
	})

	t.Run("a gone Lease is not dead", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 10, worker2)
		assert.NotEmpty(t, o.Dead())
		o.Observe(at(12), nil)
		assert.Empty(t, o.Dead())
		assert.False(t, o.Alive("worker-2"))
	})

	t.Run("a Lease without a node is no member", func(t *testing.T) {
		l := worker2.DeepCopy()
		l.Annotations = nil
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 20, l)
		assert.Empty(t, o.Dead())
		assert.False(t, o.Alive(""))
	})

	t.Run("each dead member once, sorted", func(t *testing.T) {
		copied := otherLease("main", "worker-2", "main-gateway-b", observed)
		copied.Name = "main-member-worker-2-copy"
		third := otherLease("main", "worker-2", "main-gateway-a", observed)
		third.Name = "main-member-worker-2-third"
		first := otherLease("main", "worker-1", "main-gateway-z", observed)
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 10, worker2, copied, third, first)
		assert.Equal(t, []Member{
			{Node: "worker-1", Holder: "main-gateway-z"},
			{Node: "worker-2", Holder: "main-gateway-a"},
			{Node: "worker-2", Holder: "main-gateway-b"},
		}, o.Dead())
	})

	t.Run("a node with one live Lease is alive", func(t *testing.T) {
		stale := otherLease("main", "worker-2", "main-gateway-old", observed)
		stale.Name = "main-member-worker-2-old"
		o := NewObserver(10 * time.Second)
		for s := 0; s <= 12; s += 2 {
			o.Observe(at(s), leases(stale, renewed(worker2, at(s))))
		}
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-old"}}, o.Dead())
		assert.True(t, o.Alive("worker-2"))
	})

	t.Run("Dead and Alive are safe during Observe", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		stop := make(chan struct{})
		var readers sync.WaitGroup
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = o.Dead()
					_ = o.Alive("worker-2")
				}
			}
		})
		for s := range 30 {
			o.Observe(at(s), leases(worker2))
		}
		close(stop)
		readers.Wait()
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
	})
}

// A caller that carries its members' liveness from before the observer's
// counts started, as the controller does in a gateway's status, asks
// AliveAsCarried: a node it carries as not ready counts as alive only once
// its Lease changed since the count started (carry-over item 41).
func TestAliveAsCarried(t *testing.T) {
	worker2 := otherLease("main", "worker-2", "main-gateway-b", observed)
	const notReady, ready = false, true

	t.Run("a node carried as not ready waits for a change at the start", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		for s := 0; s <= 8; s += 2 {
			o.Observe(at(s), leases(worker2))
			assert.False(t, o.AliveAsCarried("worker-2", notReady), "at %d s", s)
			assert.True(t, o.AliveAsCarried("worker-2", ready), "at %d s", s)
			assert.Empty(t, o.Dead(), "at %d s: not dead before the duration", s)
		}
		o.Observe(at(10), leases(worker2))
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
		assert.False(t, o.AliveAsCarried("worker-2", notReady))
		assert.False(t, o.AliveAsCarried("worker-2", ready))
	})

	t.Run("a renewal or a new holder makes it alive", func(t *testing.T) {
		for name, changed := range map[string]*coordinationv1.Lease{
			"renewal":    renewed(worker2, at(3)),
			"new holder": heldBy(worker2, "main-gateway-new"),
		} {
			o := NewObserver(10 * time.Second)
			observeEvery(o, 0, 2, worker2)
			assert.False(t, o.AliveAsCarried("worker-2", notReady), name)
			o.Observe(at(4), leases(changed))
			assert.True(t, o.AliveAsCarried("worker-2", notReady), name)
			assert.Empty(t, o.Dead(), name)
		}
	})

	t.Run("a Lease that appears after the start counts as changed", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		o.Observe(at(0), nil)
		o.Observe(at(2), leases(worker2))
		assert.True(t, o.AliveAsCarried("worker-2", notReady), "a Lease created since the last read")
	})

	t.Run("a lapse starts the wait again", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 10, worker2)
		assert.NotEmpty(t, o.Dead())
		// No read from 10 s to 16 s: more than half the duration.
		for s := 16; s <= 24; s += 2 {
			o.Observe(at(s), leases(worker2))
			assert.True(t, o.Alive("worker-2"), "at %d s: the count started again", s)
			assert.False(t, o.AliveAsCarried("worker-2", notReady), "at %d s", s)
		}
		o.Observe(at(26), leases(worker2))
		assert.NotEmpty(t, o.Dead(), "dead again one duration after the lapse")
	})

	t.Run("a renewal before the lapse does not count after it", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		o.Observe(at(0), leases(worker2))
		o.Observe(at(2), leases(renewed(worker2, at(1))))
		assert.True(t, o.AliveAsCarried("worker-2", notReady))
		o.Observe(at(8), leases(renewed(worker2, at(1))))
		assert.False(t, o.AliveAsCarried("worker-2", notReady), "the count started again at 8 s")
	})

	t.Run("a new duration keeps the counts", func(t *testing.T) {
		o := NewObserver(10 * time.Second)
		observeEvery(o, 0, 10, worker2)
		assert.NotEmpty(t, o.Dead())
		o.SetDuration(20 * time.Second)
		o.Observe(at(12), leases(worker2))
		assert.False(t, o.AliveAsCarried("worker-2", notReady), "a dead member stays dead")
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, o.Dead())
		o.Observe(at(20), leases(worker2))
		assert.NotEmpty(t, o.Dead(), "half the new duration since the last read is no lapse")
	})
}
