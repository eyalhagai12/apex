package sse

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// waitUntil polls cond until it returns true or a generous deadline passes -
// used below to synchronize with the goroutine running a Hub/KeyedHub's
// ServeHTTP loop, which registers/deregisters its listener asynchronously
// relative to the test's own HTTP client calls.
func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met within deadline")
}

type testMsg struct {
	Name string
	N    int
}

func (m testMsg) EventName() string        { return m.Name }
func (m testMsg) Payload() ([]byte, error) { return json.Marshal(m.N) }

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for message")
		var zero T
		return zero
	}
}

func TestHub_SendReachesAllListeners(t *testing.T) {
	h := NewHub[testMsg]()

	ch1, unsub1 := h.Subscribe()
	defer unsub1()
	ch2, unsub2 := h.Subscribe()
	defer unsub2()

	h.Send(testMsg{Name: "tick", N: 1})

	got1 := recv(t, ch1)
	got2 := recv(t, ch2)
	if got1.N != 1 || got2.N != 1 {
		t.Fatalf("expected both listeners to receive N=1, got %d and %d", got1.N, got2.N)
	}
}

func TestHub_SendWithNoListenersIsNoop(t *testing.T) {
	h := NewHub[testMsg]()
	h.Send(testMsg{Name: "tick", N: 1}) // must not panic or block
}

func TestHub_UnsubscribeStopsDelivery(t *testing.T) {
	h := NewHub[testMsg]()
	ch, unsub := h.Subscribe()
	unsub()

	if h.Len() != 0 {
		t.Fatalf("expected 0 listeners after unsubscribe, got %d", h.Len())
	}

	h.Send(testMsg{Name: "tick", N: 1})
	select {
	case v, ok := <-ch:
		t.Fatalf("expected no delivery after unsubscribe, got %+v (ok=%v)", v, ok)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestHub_SendDoesNotBlockOnFullListener(t *testing.T) {
	h := NewHub[testMsg]()
	_, unsub := h.Subscribe() // never drained
	defer unsub()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ { // far more than the internal buffer
			h.Send(testMsg{Name: "tick", N: i})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Send blocked on a full listener channel instead of dropping")
	}
}

func TestKeyedHub_IsolatesByKey(t *testing.T) {
	kh := NewKeyedHub[string, testMsg]()

	chA, unsubA := kh.hubFor("a", true).Subscribe()
	defer unsubA()
	chB, unsubB := kh.hubFor("b", true).Subscribe()
	defer unsubB()

	kh.Send("a", testMsg{Name: "tick", N: 1})

	got := recv(t, chA)
	if got.N != 1 {
		t.Fatalf("expected key a's listener to receive N=1, got %d", got.N)
	}
	select {
	case v := <-chB:
		t.Fatalf("expected key b's listener to receive nothing, got %+v", v)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestKeyedHub_SendToUnknownKeyIsNoop(t *testing.T) {
	kh := NewKeyedHub[string, testMsg]()
	kh.Send("nobody-listening", testMsg{Name: "tick", N: 1}) // must not panic
}

func TestHub_ServeHTTP_StreamsMessages(t *testing.T) {
	h := NewHub[testMsg]()
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	waitUntil(t, func() bool { return h.Len() == 1 })

	h.Send(testMsg{Name: "tick", N: 42})

	scanner := bufio.NewScanner(resp.Body)
	var eventLine, dataLine string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			eventLine = line
		case strings.HasPrefix(line, "data: "):
			dataLine = line
		}
		if eventLine != "" && dataLine != "" {
			break
		}
	}
	if eventLine != "event: tick" {
		t.Fatalf("expected event line %q, got %q", "event: tick", eventLine)
	}
	if dataLine != "data: 42" {
		t.Fatalf("expected data line %q, got %q", "data: 42", dataLine)
	}
}

func TestKeyedHub_ServeHTTP_PrunesEmptyGroupOnDisconnect(t *testing.T) {
	kh := NewKeyedHub[string, testMsg]()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kh.ServeHTTP(w, r, "k")
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	waitUntil(t, func() bool {
		h := kh.hubFor("k", false)
		return h != nil && h.Len() == 1
	})

	resp.Body.Close() // disconnect - the server's r.Context() is cancelled

	waitUntil(t, func() bool { return kh.hubFor("k", false) == nil })
}

func TestEvent_PayloadIsPassedThroughVerbatim(t *testing.T) {
	e := Event{Name: "bar", Data: []byte(`{"close":123.45}`)}
	if e.EventName() != "bar" {
		t.Fatalf("expected EventName %q, got %q", "bar", e.EventName())
	}
	data, err := e.Payload()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(data) != `{"close":123.45}` {
		t.Fatalf("expected payload to pass through verbatim, got %q", data)
	}
}
