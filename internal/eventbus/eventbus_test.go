package eventbus

import (
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

type fooEvent struct{ N int }
type barEvent struct{ S string }

func testBus() *Bus {
	return New(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handler to run")
	}
}

func TestPublish_DeliversToSubscribersOfSameType(t *testing.T) {
	b := testBus()

	got := make(chan fooEvent, 1)
	Subscribe(b, func(e fooEvent) error {
		got <- e
		return nil
	})

	Publish(b, fooEvent{N: 42})

	select {
	case e := <-got:
		if e.N != 42 {
			t.Fatalf("got N=%d, want 42", e.N)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
	}
}

func TestPublish_DeliversToAllSubscribersOfType(t *testing.T) {
	b := testBus()

	done1 := make(chan struct{})
	done2 := make(chan struct{})
	Subscribe(b, func(fooEvent) error { close(done1); return nil })
	Subscribe(b, func(fooEvent) error { close(done2); return nil })

	Publish(b, fooEvent{})

	waitFor(t, done1)
	waitFor(t, done2)
}

func TestPublish_DoesNotDeliverToOtherTypes(t *testing.T) {
	b := testBus()

	called := make(chan struct{}, 1)
	Subscribe(b, func(barEvent) error {
		called <- struct{}{}
		return nil
	})

	Publish(b, fooEvent{})

	select {
	case <-called:
		t.Fatal("barEvent subscriber should not have been called for a fooEvent publish")
	case <-time.After(100 * time.Millisecond):
		// expected: nothing arrived
	}
}

func TestPublish_DoesNotBlockCaller(t *testing.T) {
	b := testBus()

	release := make(chan struct{})
	entered := make(chan struct{})
	Subscribe(b, func(fooEvent) error {
		close(entered)
		<-release
		return nil
	})

	publishDone := make(chan struct{})
	go func() {
		Publish(b, fooEvent{})
		close(publishDone)
	}()

	select {
	case <-publishDone:
	case <-time.After(time.Second):
		t.Fatal("Publish blocked on a slow handler")
	}

	waitFor(t, entered)
	close(release)
}

func TestPublish_HandlerErrorDoesNotStopOtherHandlers(t *testing.T) {
	b := testBus()

	done := make(chan struct{})
	Subscribe(b, func(fooEvent) error { return errors.New("boom") })
	Subscribe(b, func(fooEvent) error { close(done); return nil })

	Publish(b, fooEvent{})

	waitFor(t, done)
}

func TestPublish_HandlerPanicDoesNotStopOtherHandlers(t *testing.T) {
	b := testBus()

	done := make(chan struct{})
	Subscribe(b, func(fooEvent) error { panic("boom") })
	Subscribe(b, func(fooEvent) error { close(done); return nil })

	Publish(b, fooEvent{})

	waitFor(t, done)
}
