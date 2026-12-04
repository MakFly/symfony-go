package di

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// within fails the test instead of hanging the whole suite when fn blocks.
func within(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the container is blocked: a runtime circular reference was not detected")
	}
}

type svcA struct{ b *svcB }
type svcB struct{ a *svcA }

type needsInit interface{ init() }

func (*svcA) init() {}

func short(id string) string { return id[strings.LastIndex(id, ".")+1:] }

func shortPath(err error) string {
	var circular *CircularReferenceError
	if !errors.As(err, &circular) {
		return ""
	}
	parts := make([]string, len(circular.Path))
	for i, id := range circular.Path {
		parts[i] = short(id)
	}
	return strings.Join(parts, " -> ")
}

// An initializer fetching from the container a service that depends on the
// one being initialized: invisible to Build, which only sees constructors.
func TestInitializerReentrancyIsAnErrorNotADeadlock(t *testing.T) {
	b := NewBuilder()
	b.Register(func() *svcA { return &svcA{} })
	b.Register(func(a *svcA) *svcB { return &svcB{a: a} })
	AutoconfigureInit(b, func(c *Container, _ needsInit) error {
		_, err := Get[*svcB](c)
		return err
	})
	c := mustBuild(t, b)

	within(t, func() {
		_, err := Get[*svcA](c)
		if got := shortPath(err); got != "svcA -> svcB -> svcA" {
			t.Errorf("cycle = %q (err: %v)", got, err)
		}
		// The failure is stable: asking again does not block either.
		if _, err := Get[*svcB](c); err == nil {
			t.Error("svcB must have failed too")
		}
		if _, err := Get[*svcA](c); shortPath(err) != "svcA -> svcB -> svcA" {
			t.Errorf("second call: %v", err)
		}
	})
}

// A constructor receiving the container and using it as a service locator.
func TestConstructorLocatorReentrancy(t *testing.T) {
	b := NewBuilder()
	b.Register(func(c *Container) (*svcA, error) {
		bb, err := Get[*svcB](c)
		return &svcA{b: bb}, err
	})
	b.Register(func(a *svcA) *svcB { return &svcB{a: a} })
	c := mustBuild(t, b)
	within(t, func() {
		_, err := Get[*svcB](c)
		if got := shortPath(err); got != "svcB -> svcA -> svcB" {
			t.Errorf("cycle = %q (err: %v)", got, err)
		}
	})

	// A service fetching itself.
	b = NewBuilder()
	b.Register(func(c *Container) (*svcA, error) { return Get[*svcA](c) })
	c = mustBuild(t, b)
	within(t, func() {
		_, err := Get[*svcA](c)
		if got := shortPath(err); got != "svcA -> svcA" {
			t.Errorf("cycle = %q (err: %v)", got, err)
		}
	})
}

// Using the container from a constructor is fine when there is no cycle,
// including for services other goroutines are building at the same time.
func TestLegitimateNestedAndConcurrentResolution(t *testing.T) {
	type leaf struct{}
	type node struct{ leaf *leaf }
	builds := 0
	b := NewBuilder()
	b.Register(func() *leaf {
		builds++
		time.Sleep(2 * time.Millisecond)
		return &leaf{}
	})
	b.Register(func(c *Container) (*node, error) {
		l, err := Get[*leaf](c)
		return &node{leaf: l}, err
	})
	c := mustBuild(t, b)

	within(t, func() {
		var wg sync.WaitGroup
		for range 40 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				n, err := Get[*node](c)
				if err != nil || n.leaf == nil {
					t.Errorf("Get = %v, %v", n, err)
				}
			}()
		}
		wg.Wait()
	})
	if builds != 1 {
		t.Fatalf("leaf built %d times", builds)
	}
}

// Two goroutines each building a service whose constructor fetches the
// other one: a deadlock unless the container notices.
func TestCrossGoroutineCycleIsDetected(t *testing.T) {
	aStarted, bStarted := make(chan struct{}), make(chan struct{})
	b := NewBuilder()
	b.Register(func(c *Container) (*svcA, error) {
		close(aStarted)
		<-bStarted
		bb, err := Get[*svcB](c)
		return &svcA{b: bb}, err
	})
	b.Register(func(c *Container) (*svcB, error) {
		close(bStarted)
		<-aStarted
		a, err := Get[*svcA](c)
		return &svcB{a: a}, err
	})
	c := mustBuild(t, b)

	within(t, func() {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() { defer wg.Done(); _, errs[0] = Get[*svcA](c) }()
		go func() { defer wg.Done(); _, errs[1] = Get[*svcB](c) }()
		wg.Wait()
		for i, err := range errs {
			var circular *CircularReferenceError
			if !errors.As(err, &circular) {
				t.Errorf("goroutine %d: err = %v, want a CircularReferenceError", i, err)
			}
		}
	})
}

func TestGoroutineIDsAreDistinct(t *testing.T) {
	// The reentrancy detection relies on telling goroutines apart. If a
	// future Go release changes the format this reads, this test says so.
	main := goroutineID()
	other := make(chan uint64)
	go func() { other <- goroutineID() }()
	if got := <-other; main == 0 || got == 0 || got == main {
		t.Fatalf("goroutine ids: %d and %d", main, got)
	}
	if goroutineID() != main {
		t.Fatal("the id of a goroutine must be stable")
	}
}
