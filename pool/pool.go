package pool

import (
	"log"
	"net"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/OFFICIALNITIN/load-balancer-go/backend"
)

type ServerPool struct {
	backends []*backend.Backend
	current  uint64
}

// AddBackend adds a backend to the pool.
func (s *ServerPool) AddBackend(b *backend.Backend) {
	s.backends = append(s.backends, b)
}

// NextIndex atomically increments the counter and returns the next index.
func (s *ServerPool) NextIndex() int {
	return int(atomic.AddUint64(&s.current, uint64(1)) % uint64(len(s.backends)))
}

// GetNextPeer returns the next available backend using round-robin.
func (s *ServerPool) GetNextPeer() *backend.Backend {
	if len(s.backends) == 0 {
		return nil
	}

	next := s.NextIndex()
	length := len(s.backends)

	for i := next; i < length+next; i++ {
		idx := i % length
		if s.backends[idx].IsAlive() {
			if i != next {
				atomic.StoreUint64(&s.current, uint64(idx))
			}
			return s.backends[idx]
		}
	}
	return nil
}

func isBackendAlive(u *url.URL) bool {
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *ServerPool) HealthCheck() {
	for _, backend := range s.backends {
		alive := isBackendAlive(backend.URL)
		backend.SetAlive(alive)

		status := "up"
		if !alive {
			status = "down"
		}
		log.Printf("Backend %s is %s", backend.URL, status)
	}

}

func (s *ServerPool) MarkBackendStatus(u *url.URL, alive bool) {
	for _, b := range s.backends {
		if b.URL.String() == u.String() {
			b.SetAlive(alive)
			return
		}
	}
}
