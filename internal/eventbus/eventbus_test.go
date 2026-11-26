package eventbus

import (
	"testing"
	"time"
)

func TestPublishReachesSubscriber(t *testing.T) {
	bus := New()
	_, events := bus.Subscribe(1)
	bus.Publish("task", map[string]string{"id": "one"})

	select {
	case event := <-events:
		if event.Type != "task" {
			t.Fatalf("type: %s", event.Type)
		}
		if string(event.Data) == "" {
			t.Fatal("payload missing")
		}
	case <-time.After(time.Second):
		t.Fatal("event not delivered")
	}
}

func TestUnsubscribeStopsDelivery(t *testing.T) {
	bus := New()
	id, events := bus.Subscribe(1)
	bus.Unsubscribe(id)
	if _, ok := <-events; ok {
		t.Fatal("subscription channel should be closed")
	}
	bus.Publish("task", nil)

	_ = events
}
