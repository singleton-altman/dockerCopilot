package eventbus

import (
	"encoding/json"
	"sync"
	"time"
)

type Event struct {
	Seq  uint64          `json:"seq"`
	Type string          `json:"type"`
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data,omitempty"`
}

type Bus struct {
	mu         sync.RWMutex
	seq        uint64
	closed     bool
	nextID     uint64
	subs       map[uint64]chan Event
	maxPayload int
}

func New() *Bus {
	return &Bus{
		subs:       make(map[uint64]chan Event),
		maxPayload: 64 << 10,
	}
}

func (b *Bus) Subscribe(buffer int) (uint64, <-chan Event) {
	if buffer < 1 {
		buffer = 1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	ch := make(chan Event, buffer)
	b.subs[b.nextID] = ch
	return b.nextID, ch
}

func (b *Bus) Unsubscribe(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch, ok := b.subs[id]; ok {
		delete(b.subs, id)
		close(ch)
	}
}

func (b *Bus) Publish(eventType string, data any) {
	payload, err := json.Marshal(data)
	if err != nil || len(payload) > b.maxPayload {
		payload = nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(b.subs) == 0 {
		return
	}
	b.seq++
	event := Event{
		Seq:  b.seq,
		Type: eventType,
		At:   time.Now().UTC(),
		Data: payload,
	}
	for _, ch := range b.subs {
		select {
		case ch <- event:
		default:
		}
	}
}

func (b *Bus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}
