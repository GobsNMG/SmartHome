package api

import (
	"encoding/json"
	"sync"
)

// SSEHub fans out server-sent events to connected clients while enforcing a
// hard ceiling on concurrent connections to protect Raspberry Pi 4 resources.
type SSEHub struct {
	maxClients int
	mu         sync.Mutex
	clients    map[chan []byte]struct{}
}

func NewSSEHub(maxClients int) *SSEHub {
	if maxClients < 1 {
		maxClients = 20
	}
	return &SSEHub{
		maxClients: maxClients,
		clients:    map[chan []byte]struct{}{},
	}
}

func (h *SSEHub) Broadcast(event string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	msg := []byte("event: " + event + "\ndata: " + string(b) + "\n\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default: // slow client: drop, the next state push catches it up
		}
	}
}

func (h *SSEHub) Add() (chan []byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= h.maxClients {
		return nil, false
	}
	c := make(chan []byte, 32)
	h.clients[c] = struct{}{}
	return c, true
}

func (h *SSEHub) Remove(c chan []byte) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

func (h *SSEHub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}
