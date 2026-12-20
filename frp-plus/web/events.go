package web

import (
	"fmt"
	"net/http"
	"time"
)

// ServeEvents streams the public snapshot as server-sent events: one at once
// and one on every interval, until the client leaves, stop closes or a write
// takes longer than five seconds. slots bounds the concurrent streams. latest
// returns the bytes encoded at publish time, so no stream encodes for itself;
// it is nil before the first snapshot.
func ServeEvents(w http.ResponseWriter, r *http.Request, stop <-chan struct{}, slots chan struct{}, interval time.Duration, latest func() *[]byte) {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		http.Error(w, "try later", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		data := latest()
		if data == nil || controller.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", *data); err != nil || controller.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-stop:
			return
		case <-tick.C:
		}
	}
}
