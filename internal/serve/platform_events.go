package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/dropshelf/dropshelf/internal/bus"
	"github.com/dropshelf/dropshelf/internal/docfilter"
)

// events is GET /_dropshelf/db/{collection}/_events (design section 8.3): ready first with the seq
// it stands at, then a replay or a reset, then live events and heartbeats. Every heartbeat first
// asks the check the drop host built whether this stream may still exist.
func (p *Platform) events(w http.ResponseWriter, r *http.Request) {
	pr := platformRequestFrom(r.Context())
	c, ok := p.collection(w, r)
	if !ok {
		return
	}
	if p.Bus == nil {
		WriteProblem(w, r, http.StatusNotImplemented, "Not available", "realtime is not available on this replica")
		return
	}
	conds, err := docfilter.Parse(r.URL.Query()["where"])
	if err != nil {
		p.writeDocError(w, r, err)
		return
	}
	// Last-Event-ID is the fresher of the two: a stream the client opened with ?since= is later
	// reconnected by the browser itself, which keeps the URL and sends the last id it saw.
	sinceText := r.URL.Query().Get("since")
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		sinceText = id
	}
	var since int64
	hasSince := sinceText != ""
	if hasSince {
		since, err = strconv.ParseInt(sinceText, 10, 64)
		if err != nil || since < 0 {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid since", "since and Last-Event-ID are the id of an event this drop sent.")
			return
		}
	}
	sub, attach, err := p.Bus.Subscribe(pr.drop.ID, c, pr.principal.UserID, conds, since, hasSince)
	if errors.Is(err, bus.ErrFull) {
		w.Header().Set("Retry-After", "5")
		WriteProblem(w, r, http.StatusServiceUnavailable, "Too many streams", "This replica's stream limit is reached. Retry shortly.")
		return
	}
	if err != nil {
		p.storeFailure(w, r, err)
		return
	}
	defer sub.Close()

	// The controller reaches the connection through every wrapper's Unwrap (the metrics and panic
	// middleware wrap the writer), where a type assertion on w would find no Flusher.
	rc := http.NewResponseController(w)
	hb := p.Heartbeat
	if hb <= 0 {
		hb = 25 * time.Second
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	write := func(id *int64, event string, data any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(2 * hb))
		body, err := json.Marshal(data)
		if err != nil {
			return false
		}
		if id != nil {
			if _, err := fmt.Fprintf(w, "id: %d\n", *id); err != nil {
				return false
			}
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, body); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	send := func(ev *bus.Event) bool {
		// An archive and restore can both happen between heartbeats.
		if verdict := pr.check(r.Context()); verdict != StreamKeep {
			if verdict == StreamRefuse {
				write(nil, "reset", struct{}{})
			}
			return false
		}
		switch ev.Type {
		case "change":
			return write(&ev.Seq, "change", docRepr(ev.Doc))
		case "delete":
			return write(&ev.Seq, "delete", map[string]string{"id": ev.ID})
		default:
			return write(nil, "reset", struct{}{})
		}
	}
	// A resume inside coverage stands at since until its replay is out: were ready to carry the
	// head, a drop part way through the replay would resume past the events it had not yet sent.
	ready := attach.Ready
	if hasSince && !attach.Reset {
		ready = since
	}
	if !write(&ready, "ready", struct{}{}) {
		return
	}
	if attach.Reset {
		if !write(nil, "reset", struct{}{}) {
			return
		}
	}
	for _, ev := range attach.Replay {
		if !send(ev) {
			return
		}
	}
	ticker := time.NewTicker(hb)
	defer ticker.Stop()
	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				if sub.Reason() == "reset" {
					write(nil, "reset", struct{}{})
				}
				return
			}
			if !send(ev) {
				return
			}
		case <-ticker.C:
			switch pr.check(r.Context()) {
			case StreamKeep:
				if !write(nil, "heartbeat", struct{}{}) {
					return
				}
			case StreamRefuse:
				write(nil, "reset", struct{}{})
				return
			default: // StreamRenew, StreamUnavailable: close quietly, the reconnect decides
				return
			}
		case <-r.Context().Done():
			return
		case <-p.Draining:
			return
		}
	}
}
