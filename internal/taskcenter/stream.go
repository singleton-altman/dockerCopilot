package taskcenter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/eventbus"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
)

func StreamHandler(svcCtx *svc.ServiceContext, bus *eventbus.Bus) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		subscriptionID, events := bus.Subscribe(32)
		defer bus.Unsubscribe(subscriptionID)
		writeEvent(w, "ready", map[string]string{
			"startedAt": time.Now().UTC().Format(time.RFC3339),
		})
		digest := SnapshotDigest(svcCtx)
		writeEvent(w, "tasks", BuildSnapshot(r.Context(), svcCtx))
		flusher.Flush()

		snapshotTicker := time.NewTicker(5 * time.Second)
		defer snapshotTicker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case event, ok := <-events:
				if !ok {
					return
				}
				payload, err := json.Marshal(event)
				if err != nil {
					continue
				}
				fmt.Fprintf(w, "event: update\ndata: %s\n\n", payload)
				flusher.Flush()
			case <-snapshotTicker.C:
				next := SnapshotDigest(svcCtx)
				if next == digest {
					fmt.Fprint(w, ": keepalive\n\n")
					flusher.Flush()
					continue
				}
				digest = next
				writeEvent(w, "tasks", BuildSnapshot(r.Context(), svcCtx))
				flusher.Flush()
			}
		}
	}
}

func writeEvent(w http.ResponseWriter, name string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
}
