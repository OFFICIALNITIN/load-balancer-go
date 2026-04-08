package server

import (
	"log"
	"net/http"

	"github.com/OFFICIALNITIN/load-balancer-go/pool"
)

type contextKey int

const (
	AttemptsKey contextKey = iota
	RetryKey
)

func GetAttemptsFromContext(r *http.Request) int {
	if attempts, ok := r.Context().Value(AttemptsKey).(int); ok {
		return attempts
	}

	return 1
}

func GetRetryFromContext(r *http.Request) int {
	if retry, ok := r.Context().Value(RetryKey).(int); ok {
		return retry
	}

	return 0
}

// NewLbHandler returns an http.HandlerFunc that load-balances across the given pool.
func NewLbHandler(sp *pool.ServerPool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		attempts := GetAttemptsFromContext(r)
		if attempts > 3 {
			log.Printf("%s(%s) Max retries exceeded\n", r.RemoteAddr, r.URL.Path)
			http.Error(w, "Service not available", http.StatusServiceUnavailable)
			return
		}

		peer := sp.GetNextPeer()
		if peer != nil {
			peer.ReverseProxy.ServeHTTP(w, r)
			return
		}

		http.Error(w, "Service not available", http.StatusServiceUnavailable)
	}
}
