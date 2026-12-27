package bg

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPool_RunsTasks(t *testing.T) {
	p := New("test", 4, 100)
	var ran atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		ok := p.Go("t", func() {
			defer wg.Done()
			ran.Add(1)
		})
		if !ok {
			wg.Done() // task wasn't scheduled
		}
	}
	wg.Wait()
	if ran.Load() != 20 {
		t.Fatalf("ran %d tasks, want 20", ran.Load())
	}
}

func TestPool_RecoversPanic(t *testing.T) {
	p := New("test", 2, 10)
	done := make(chan struct{})
	// A panicking task must not crash the process and must release its slot.
	p.Go("panicker", func() {
		defer close(done)
		panic("boom")
	})
	<-done
	// The pool is still usable afterwards.
	ok := make(chan struct{})
	p.Go("after", func() { close(ok) })
	select {
	case <-ok:
	case <-time.After(2 * time.Second):
		t.Fatal("pool unusable after a panicking task")
	}
}

func TestPool_DropsWhenOverCeiling(t *testing.T) {
	// maxConcurrent 1, maxInFlight 1: the first task occupies the only slot;
	// while it blocks, further submissions exceed the ceiling and are dropped.
	p := New("test", 1, 1)
	release := make(chan struct{})
	started := make(chan struct{})
	if !p.Go("blocker", func() { close(started); <-release }) {
		t.Fatal("first task should be accepted")
	}
	<-started
	if p.Go("excess", func() {}) {
		t.Fatal("task over the in-flight ceiling should be dropped")
	}
	close(release)
}
