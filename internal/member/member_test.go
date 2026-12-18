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
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const testNS = "dialin-system"

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
}

func newMembership(c *fake.Clientset, clk *fakeClock, identity string) *Membership {
	return New(Options{
		Client: c, Namespace: testNS, Gateway: "main", Node: "worker-1", Identity: identity, Now: clk.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func otherLease(gateway, node, holder string, renew time.Time) *coordinationv1.Lease {
	d := int32(10)
	mt := metav1.NewMicroTime(renew)
	return &coordinationv1.Lease{
		Name: LeaseName(gateway, node), Namespace: testNS,
		Labels:      map[string]string{gatewayLabel: gateway, managedByKey: managedByName},
		Annotations: map[string]string{AnnotationNode: node},
		Spec:        coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &d, RenewTime: &mt},
	}
}

func getLease(t *testing.T, c *fake.Clientset, name string) *coordinationv1.Lease {
	t.Helper()
	l, err := c.CoordinationV1().Leases(testNS).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return l
}

func setRenew(t *testing.T, c *fake.Clientset, name string, renew time.Time) {
	t.Helper()
	l := getLease(t, c, name)
	mt := metav1.NewMicroTime(renew)
	l.Spec.RenewTime = &mt
	_, err := c.CoordinationV1().Leases(testNS).Update(context.Background(), l, metav1.UpdateOptions{})
	require.NoError(t, err)
}

// failWhile makes every call of verb on Leases fail while the returned flag is
// set.
func failWhile(c *fake.Clientset, verb string) *atomic.Bool {
	failing := &atomic.Bool{}
	c.PrependReactor(verb, "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failing.Load() {
			return true, nil, errors.New("api down")
		}
		return false, nil, nil
	})
	return failing
}

// logRecords is a log sink that keeps the records of a Membership.
type logRecords struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (l *logRecords) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRecords) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r)
	return nil
}
func (l *logRecords) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRecords) WithGroup(string) slog.Handler      { return l }

// count returns the number of records with the level and message.
func (l *logRecords) count(level slog.Level, msg string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.recs {
		if r.Level == level && r.Message == msg {
			n++
		}
	}
	return n
}

func TestLeaseCreatedAndRenewed(t *testing.T) {
	c := fake.NewSimpleClientset()
	clk := newClock()
	m := newMembership(c, clk, "main-gateway-x7k2p")

	_, err := m.Step(context.Background())
	require.NoError(t, err)

	l := getLease(t, c, "main-member-worker-1")
	assert.Equal(t, "main-gateway-x7k2p", *l.Spec.HolderIdentity)
	assert.EqualValues(t, 10, *l.Spec.LeaseDurationSeconds)
	assert.Equal(t, "main", l.Labels["dialin.bluedynamics.eu/gateway"])
	assert.Equal(t, "cloud-dialin", l.Labels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "worker-1", l.Annotations["dialin.bluedynamics.eu/node"])
	first := l.Spec.RenewTime.Time

	clk.Advance(2 * time.Second)
	_, err = m.Step(context.Background())
	require.NoError(t, err)
	l = getLease(t, c, "main-member-worker-1")
	assert.Equal(t, 2*time.Second, l.Spec.RenewTime.Sub(first))
}

func TestTakesOverThePredecessorsLease(t *testing.T) {
	clk := newClock()
	old := otherLease("main", "worker-1", "main-gateway-old", clk.Now().Add(-time.Minute))
	c := fake.NewSimpleClientset(old)
	m := newMembership(c, clk, "main-gateway-new")

	_, err := m.Step(context.Background())
	require.NoError(t, err)

	l := getLease(t, c, "main-member-worker-1")
	assert.Equal(t, "main-gateway-new", *l.Spec.HolderIdentity)
	require.NotNil(t, l.Spec.LeaseTransitions)
	assert.EqualValues(t, 1, *l.Spec.LeaseTransitions)
	assert.WithinDuration(t, clk.Now(), l.Spec.AcquireTime.Time, time.Millisecond)
	assert.Empty(t, m.Dead())
}

func TestDeadAfterTheDurationWithoutChange(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "main-gateway-b", clk.Now()))
	m := newMembership(c, clk, "main-gateway-a")
	ctx := context.Background()

	for elapsed := 0; elapsed <= 8; elapsed += 2 {
		_, err := m.Step(ctx)
		require.NoError(t, err)
		assert.Empty(t, m.Dead(), "at %d s", elapsed)
		clk.Advance(2 * time.Second)
	}
	_, err := m.Step(ctx) // 10 s
	require.NoError(t, err)
	assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, m.Dead())

	setRenew(t, c, "main-member-worker-2", clk.Now())
	clk.Advance(2 * time.Second)
	_, err = m.Step(ctx)
	require.NoError(t, err)
	assert.Empty(t, m.Dead())
}

// A Lease duration of 0 s or less, which another writer may set, counts as
// the default duration, not as dead at first sight.
func TestDurationOfZeroOrLessTakesTheDefault(t *testing.T) {
	for _, seconds := range []int32{0, -5} {
		clk := newClock()
		lease := otherLease("main", "worker-2", "main-gateway-b", clk.Now())
		lease.Spec.LeaseDurationSeconds = &seconds
		c := fake.NewSimpleClientset(lease)
		m := newMembership(c, clk, "main-gateway-a")
		ctx := context.Background()

		for elapsed := 0; elapsed <= 8; elapsed += 2 {
			_, err := m.Step(ctx)
			require.NoError(t, err)
			assert.Empty(t, m.Dead(), "duration %d s, at %d s", seconds, elapsed)
			clk.Advance(2 * time.Second)
		}
		_, err := m.Step(ctx) // 10 s, the default duration
		require.NoError(t, err)
		assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-b"}}, m.Dead(), "duration %d s", seconds)
	}
}

func TestJudgesByItsOwnClock(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(
		otherLease("main", "past", "h", clk.Now().Add(-time.Hour)),
		otherLease("main", "ahead", "h", clk.Now().Add(time.Hour)),
	)
	m := newMembership(c, clk, "me")
	ctx := context.Background()

	for range 8 {
		setRenew(t, c, "main-member-past", clk.Now().Add(-time.Hour))
		_, err := m.Step(ctx)
		require.NoError(t, err)
		clk.Advance(2 * time.Second)
	}
	assert.Equal(t, []Member{{Node: "ahead", Holder: "h"}}, m.Dead())
}

func TestGapStartsTheCountAgain(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "h", clk.Now()))
	m := newMembership(c, clk, "me")
	ctx := context.Background()
	_, err := m.Step(ctx)
	require.NoError(t, err)

	listFails := failWhile(c, "list")
	listFails.Store(true)
	for range 15 {
		clk.Advance(2 * time.Second)
		_, err = m.Step(ctx)
		require.Error(t, err)
	}
	listFails.Store(false)

	clk.Advance(2 * time.Second)
	for elapsed := 0; elapsed <= 8; elapsed += 2 {
		_, err = m.Step(ctx)
		require.NoError(t, err)
		assert.Empty(t, m.Dead(), "%d s after the first good step", elapsed)
		clk.Advance(2 * time.Second)
	}
	_, err = m.Step(ctx)
	require.NoError(t, err)
	assert.Equal(t, []Member{{Node: "worker-2", Holder: "h"}}, m.Dead())
}

func TestRecoveredAfterALapse(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset()
	m := newMembership(c, clk, "me")
	ctx := context.Background()

	rec, err := m.Step(ctx)
	require.NoError(t, err)
	assert.False(t, rec, "first renewal of a process")

	failing := failWhile(c, "update")
	failing.Store(true)
	for range 3 { // 6 s of failures
		clk.Advance(2 * time.Second)
		rec, err = m.Step(ctx)
		require.Error(t, err)
		assert.False(t, rec)
	}
	failing.Store(false)
	clk.Advance(2 * time.Second)
	rec, err = m.Step(ctx)
	require.NoError(t, err)
	assert.True(t, rec)
	clk.Advance(2 * time.Second)
	rec, err = m.Step(ctx)
	require.NoError(t, err)
	assert.False(t, rec)

	// A failure of 2 s is no lapse.
	failing.Store(true)
	clk.Advance(2 * time.Second)
	_, err = m.Step(ctx)
	require.Error(t, err)
	failing.Store(false)
	clk.Advance(2 * time.Second)
	rec, err = m.Step(ctx)
	require.NoError(t, err)
	assert.False(t, rec)
}

func TestOtherGatewaysAreIgnored(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("other", "worker-9", "h", clk.Now()))
	m := newMembership(c, clk, "me")
	for range 10 {
		_, err := m.Step(context.Background())
		require.NoError(t, err)
		clk.Advance(2 * time.Second)
	}
	assert.Empty(t, m.Dead())
}

func TestLeaseNameLength(t *testing.T) {
	a := LeaseName("main", strings.Repeat("a", 249)+"x")
	b := LeaseName("main", strings.Repeat("a", 249)+"y")
	assert.LessOrEqual(t, len(a), 253)
	assert.LessOrEqual(t, len(b), 253)
	assert.NotEqual(t, a, b)
	assert.Empty(t, validation.IsDNS1123Subdomain(a))
	assert.Equal(t, "main-member-worker-1", LeaseName("main", "worker-1"))
}

// A new holder with the same renewTime restarts the count: the Lease changed
// hands, so the member is alive.
func TestHolderChangeKeepsMemberAlive(t *testing.T) {
	clk := newClock()
	renew := clk.Now()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "main-gateway-old", renew))
	m := newMembership(c, clk, "me")
	ctx := context.Background()

	for range 4 { // 0 s to 6 s
		_, err := m.Step(ctx)
		require.NoError(t, err)
		clk.Advance(2 * time.Second)
	}
	// At 8 s a new pod takes the Lease over, with the old renewTime.
	l := getLease(t, c, "main-member-worker-2")
	holder := "main-gateway-new"
	l.Spec.HolderIdentity = &holder
	_, err := c.CoordinationV1().Leases(testNS).Update(ctx, l, metav1.UpdateOptions{})
	require.NoError(t, err)

	for elapsed := 8; elapsed <= 16; elapsed += 2 {
		_, err := m.Step(ctx)
		require.NoError(t, err)
		assert.Empty(t, m.Dead(), "at %d s, the holder changed at 8 s", elapsed)
		clk.Advance(2 * time.Second)
	}
	_, err = m.Step(ctx) // 18 s: the new holder's Lease did not change for 10 s
	require.NoError(t, err)
	assert.Equal(t, []Member{{Node: "worker-2", Holder: "main-gateway-new"}}, m.Dead())
}

// A member whose Lease is gone is not dead: a pod acts only on Leases that
// exist.
func TestGoneLeaseIsNotDead(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "h", clk.Now()))
	m := newMembership(c, clk, "me")
	ctx := context.Background()
	for range 6 { // 0 s to 10 s
		_, err := m.Step(ctx)
		require.NoError(t, err)
		clk.Advance(2 * time.Second)
	}
	require.Equal(t, []Member{{Node: "worker-2", Holder: "h"}}, m.Dead())

	require.NoError(t, c.CoordinationV1().Leases(testNS).Delete(ctx, "main-member-worker-2", metav1.DeleteOptions{}))
	_, err := m.Step(ctx)
	require.NoError(t, err)
	assert.Empty(t, m.Dead())
}

// The own node is never judged dead, whoever holds a Lease that names it and
// however old it is.
func TestOwnNodeIsNeverDead(t *testing.T) {
	clk := newClock()
	stale := otherLease("main", "worker-1", "main-gateway-old", clk.Now().Add(-time.Hour))
	stale.Name = "main-member-worker-1-copy" // another name, same node annotation
	c := fake.NewSimpleClientset(stale)
	m := newMembership(c, clk, "me")
	for range 10 {
		_, err := m.Step(context.Background())
		require.NoError(t, err)
		assert.Empty(t, m.Dead())
		clk.Advance(2 * time.Second)
	}
}

func TestCreatedLeaseFields(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset()
	m := New(Options{
		Client: c, Namespace: testNS, Gateway: "main", Node: "worker-1", Identity: "main-gateway-x7k2p",
		Duration: 30 * time.Second, Now: clk.Now, Logger: slog.New(slog.DiscardHandler),
	})
	_, err := m.Step(context.Background())
	require.NoError(t, err)

	l := getLease(t, c, "main-member-worker-1")
	assert.Equal(t, testNS, l.Namespace)
	assert.Equal(t, map[string]string{
		"dialin.bluedynamics.eu/gateway": "main",
		"app.kubernetes.io/managed-by":   "cloud-dialin",
	}, l.Labels)
	assert.Equal(t, map[string]string{"dialin.bluedynamics.eu/node": "worker-1"}, l.Annotations)
	require.NotNil(t, l.Spec.HolderIdentity)
	assert.Equal(t, "main-gateway-x7k2p", *l.Spec.HolderIdentity)
	require.NotNil(t, l.Spec.LeaseDurationSeconds)
	assert.EqualValues(t, 30, *l.Spec.LeaseDurationSeconds)
	require.NotNil(t, l.Spec.AcquireTime)
	require.NotNil(t, l.Spec.RenewTime)
	assert.True(t, clk.Now().Equal(l.Spec.AcquireTime.Time))
	assert.True(t, clk.Now().Equal(l.Spec.RenewTime.Time))
	require.NotNil(t, l.Spec.LeaseTransitions)
	assert.EqualValues(t, 0, *l.Spec.LeaseTransitions)
}

// With Owner set the Lease is owned by the gateway, also a Lease from before
// that had no owner (C34); the reference never blocks the owner's deletion
// (K3).
func TestLeaseOwner(t *testing.T) {
	owner := &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: "main", UID: "gateway-uid",
	}
	step := func(c *fake.Clientset, owner *metav1.OwnerReference) {
		_, err := New(Options{
			Client: c, Namespace: testNS, Gateway: "main", Node: "worker-1", Identity: "gw-new", Owner: owner,
			Now: newClock().Now, Logger: slog.New(slog.DiscardHandler),
		}).Step(context.Background())
		require.NoError(t, err)
	}

	c := fake.NewSimpleClientset()
	step(c, owner)
	assert.Equal(t, []metav1.OwnerReference{*owner}, getLease(t, c, "main-member-worker-1").OwnerReferences, "created")

	c = fake.NewSimpleClientset(otherLease("main", "worker-1", "gw-old", newClock().Now()))
	step(c, owner)
	assert.Equal(t, []metav1.OwnerReference{*owner}, getLease(t, c, "main-member-worker-1").OwnerReferences, "renewed")

	c = fake.NewSimpleClientset()
	step(c, nil)
	assert.Empty(t, getLease(t, c, "main-member-worker-1").OwnerReferences, "without Owner")
}

// A name cut at 253 characters never ends in "." or "-", which a DNS subdomain
// forbids at the end of a label.
func TestLeaseNameCutEndsAlphanumeric(t *testing.T) {
	// "main-member-" is 12 characters; the cut keeps the first 242 of the name.
	for _, sep := range []string{".", "-", ".-", "-."} {
		node := strings.Repeat("a", 242-12-len(sep)) + sep + strings.Repeat("b", 30)
		full := "main-member-" + node
		require.Greater(t, len(full), 253)
		require.True(t, strings.HasSuffix(full[:242], sep), "the cut falls behind %q", sep)

		name := LeaseName("main", node)
		assert.LessOrEqual(t, len(name), 253, sep)
		assert.Empty(t, validation.IsDNS1123Subdomain(name), "%q: %q", sep, name)
		assert.NotContains(t, name, "-.")
		assert.NotContains(t, name, ".-")
	}
}

func TestReadFailureWarnsOncePerStep(t *testing.T) {
	t.Run("a failed read logs one warning per step", func(t *testing.T) {
		clk := newClock()
		c := fake.NewSimpleClientset()
		logs := &logRecords{}
		m := New(Options{
			Client: c, Namespace: testNS, Gateway: "main", Node: "worker-1", Identity: "me",
			Now: clk.Now, Logger: slog.New(logs),
		})
		failWhile(c, "list").Store(true)
		for i := 1; i <= 3; i++ {
			_, err := m.Step(context.Background())
			require.Error(t, err)
			assert.Equal(t, i, logs.count(slog.LevelWarn, "listing member leases failed"))
			clk.Advance(2 * time.Second)
		}
	})

	t.Run("a dead member is logged once", func(t *testing.T) {
		clk := newClock()
		c := fake.NewSimpleClientset(otherLease("main", "worker-2", "h", clk.Now()))
		logs := &logRecords{}
		m := New(Options{
			Client: c, Namespace: testNS, Gateway: "main", Node: "worker-1", Identity: "me",
			Now: clk.Now, Logger: slog.New(logs),
		})
		for range 10 { // 0 s to 18 s; dead from 10 s on
			_, err := m.Step(context.Background())
			require.NoError(t, err)
			clk.Advance(2 * time.Second)
		}
		require.Equal(t, []Member{{Node: "worker-2", Holder: "h"}}, m.Dead())
		assert.Equal(t, 1, logs.count(slog.LevelWarn, "member judged dead"))
	})
}

// Dead is read by other goroutines while the member loop steps; run under
// -race.
func TestDeadIsSafeDuringStep(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "h", clk.Now()))
	m := newMembership(c, clk, "me")
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 2 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = m.Dead()
				}
			}
		})
	}
	for range 30 { // the member turns dead on the way
		_, err := m.Step(context.Background())
		require.NoError(t, err)
		clk.Advance(time.Second)
	}
	close(stop)
	readers.Wait()
	assert.Equal(t, []Member{{Node: "worker-2", Holder: "h"}}, m.Dead())
}

// Two Leases that name the same node and holder give one dead member; a
// third with another holder gives a second (carry-over item 17).
func TestDeadListsEachMemberOnce(t *testing.T) {
	clk := newClock()
	copied := otherLease("main", "worker-2", "main-gateway-b", clk.Now())
	copied.Name = "main-member-worker-2-copy"
	third := otherLease("main", "worker-2", "main-gateway-c", clk.Now())
	third.Name = "main-member-worker-2-third"
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "main-gateway-b", clk.Now()), copied, third)
	m := newMembership(c, clk, "me")
	for range 6 { // 0 s to 10 s
		_, err := m.Step(context.Background())
		require.NoError(t, err)
		clk.Advance(2 * time.Second)
	}
	assert.Equal(t, []Member{
		{Node: "worker-2", Holder: "main-gateway-b"},
		{Node: "worker-2", Holder: "main-gateway-c"},
	}, m.Dead())
}

// The judging time is taken before the API calls, so a slow read cannot make
// a Lease renewed in time look expired (carry-over item 18).
func TestNowIsTakenBeforeTheAPICalls(t *testing.T) {
	clk := newClock()
	c := fake.NewSimpleClientset(otherLease("main", "worker-2", "h", clk.Now()))
	m := newMembership(c, clk, "me")
	ctx := context.Background()
	for elapsed := 0; elapsed <= 8; elapsed += 2 {
		if elapsed > 0 {
			clk.Advance(2 * time.Second)
		}
		_, err := m.Step(ctx)
		require.NoError(t, err)
	}

	slow := &atomic.Bool{}
	c.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		if slow.Load() {
			clk.Advance(2 * time.Second)
		}
		return false, nil, nil
	})
	clk.Advance(time.Second)
	slow.Store(true)
	_, err := m.Step(ctx) // starts at 9 s; the list answers at 11 s
	require.NoError(t, err)
	assert.Empty(t, m.Dead(), "judged at 9 s, within the duration")

	slow.Store(false)
	_, err = m.Step(ctx) // 11 s
	require.NoError(t, err)
	assert.Equal(t, []Member{{Node: "worker-2", Holder: "h"}}, m.Dead())
}
