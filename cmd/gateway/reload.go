package main

import (
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/revanth0109/llm-gateway/internal/config"
)

// handlerStore serves requests through the current handler. A config reload
// replaces the handler atomically, so in-flight requests finish on the old
// handler and new requests use the new one.
type handlerStore struct {
	current atomic.Pointer[http.Handler]
}

func (s *handlerStore) set(h http.Handler) { s.current.Store(&h) }

func (s *handlerStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := s.current.Load()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	(*h).ServeHTTP(w, r)
}

// reloadable loads the config file again, builds a new handler and swaps it
// in. A failed load or build keeps the old handler active.
type reloadable struct {
	store *handlerStore
	path  string
	build func(*config.Config) (http.Handler, int, error)
	log   *slog.Logger
	mu    sync.Mutex
}

func (r *reloadable) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, _, err := config.Load(r.path)
	if err != nil {
		return err
	}
	h, routes, err := r.build(c)
	if err != nil {
		return err
	}
	r.store.set(h)
	if r.log != nil {
		r.log.Info("config reloaded", "path", r.path, "routes", routes)
	}
	return nil
}
