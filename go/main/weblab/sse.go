package weblab

import (
	"net/http"
	"time"
)

// handleEvents streams Server-Sent Events: "evt" per cache event, "state"
// every 500 ms (and once on connect), and a ": ping" comment every 15 s.
func (b *Bridge) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming not supported")
		return
	}
	ch := make(chan string, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	first := stateMsg(b.stateLocked())
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	w.Write([]byte(first))
	fl.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		var msg string
		select {
		case <-r.Context().Done():
			return
		case <-b.done:
			return
		case <-ping.C:
			msg = ": ping\n\n"
		case msg = <-ch:
		}
		if _, err := w.Write([]byte(msg)); err != nil {
			return
		}
		fl.Flush()
	}
}
