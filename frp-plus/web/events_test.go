package web

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestServeEventsSendsAtOnceRepeatsAndReleasesItsSlot(t *testing.T) {
	stop := make(chan struct{})
	slots := make(chan struct{}, 1)
	var published atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeEvents(w, r, stop, slots, 20*time.Millisecond, func() *[]byte {
			data := []byte(fmt.Sprintf(`{"n":%d}`, published.Add(1)))
			return &data
		})
	}))
	defer server.Close()
	res, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" || res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatal(res.Header)
	}
	reader := bufio.NewReader(res.Body)
	for _, want := range []string{`{"n":1}`, `{"n":2}`} {
		var frame string
		for range 3 {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			frame += line
		}
		if frame != "event: snapshot\ndata: "+want+"\n\n" {
			t.Fatalf("frame %q", frame)
		}
	}
	// The only slot is taken.
	busy, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	busy.Body.Close()
	if busy.StatusCode != http.StatusServiceUnavailable {
		t.Fatal(busy.StatusCode)
	}
	// Stopping the service ends the stream and frees the slot.
	close(stop)
	if _, err = io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(slots) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("slot not released")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestServeEventsEndsWithoutASnapshot(t *testing.T) {
	recorder := httptest.NewRecorder()
	ServeEvents(recorder, httptest.NewRequest("GET", "/events/public", nil), nil, make(chan struct{}, 1), time.Hour, func() *[]byte { return nil })
	if recorder.Body.Len() != 0 {
		t.Fatal(recorder.Body.String())
	}
}
