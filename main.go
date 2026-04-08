package main

import (
	"context"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/OFFICIALNITIN/load-balancer-go/backend"
	"github.com/OFFICIALNITIN/load-balancer-go/config"
	"github.com/OFFICIALNITIN/load-balancer-go/pool"
	"github.com/OFFICIALNITIN/load-balancer-go/server"
)

func main() {
	cfg, err := config.Load("config.yaml")
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	log.Printf("Config loaded: port=%s, backends=%d. health_interval=%s", cfg.Port, len(cfg.Backends), cfg.HealthCheckInterval)

	serverPool := &pool.ServerPool{}

	for _, b := range cfg.Backends {
		parsedUrl, err := url.Parse(b.URL)
		if err != nil {
			log.Fatalf("Failed to parse %s: %v", b.URL, err)
		}

		proxy := httputil.NewSingleHostReverseProxy(parsedUrl)

		proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("Error reaching backend %s: %v", parsedUrl.Host, err)

			retries := server.GetRetryFromContext(r)

			if retries < 3 {
				ctx := context.WithValue(r.Context(), server.RetryKey, retries+1)
				proxy.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			serverPool.MarkBackendStatus(parsedUrl, false)
			attempts := server.GetAttemptsFromContext(r)
			ctx := context.WithValue(r.Context(), server.AttemptsKey, attempts+1)
			server.NewLbHandler(serverPool)(w, r.WithContext(ctx))
		}
		serverPool.AddBackend(&backend.Backend{
			URL:          parsedUrl,
			Alive:        true,
			ReverseProxy: proxy,
		})
	}

	serverPool.HealthCheck()

	go func() {
		t := time.NewTicker(cfg.HealthCheckInterval)
		for range t.C {
			log.Println("Running health check")
			serverPool.HealthCheck()
		}
	}()

	srv := http.Server{
		Addr:    ":" + cfg.Port,
		Handler: http.HandlerFunc(server.NewLbHandler(serverPool)),

		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	log.Printf("Load Balancer starting on port %s", srv.Addr)

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	quit := make(chan os.Signal)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutdown signal received. Draining in-flight requests...")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatal("Server forced to shutdown:", err)
	}

	log.Println("Server exited")
}
