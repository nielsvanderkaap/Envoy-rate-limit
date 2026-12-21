// Command gateway serves, for Envoy:
//   - gRPC: external authorization (OAuth2 + API keys), which also returns the limits
//     the Envoy rate limit server enforces
//   - HTTP: the self-service API key endpoints (reached only through Envoy)
//
// Settings come from GATEWAY_* environment variables (e.g. GATEWAY_DATABASE_URL,
// GATEWAY_CACHE_TTL=10s); see .env.example.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"

	"example.com/llm-gateway/internal/apikeys"
	"example.com/llm-gateway/internal/authz"
	"example.com/llm-gateway/internal/cache"
	"example.com/llm-gateway/internal/config"
	"example.com/llm-gateway/internal/store"
)

func main() {
	cfg, source := loadConfig()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(cfg.Database.URL)
	if err != nil {
		log.Fatalf("GATEWAY_DATABASE_URL: %v", err)
	}
	poolCfg.MaxConns = cfg.Database.MaxConns
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()
	st := store.New(pool)

	// Revoked keys and changed limits take effect within GATEWAY_CACHE_TTL.
	principals := cache.New[string, store.Principal](cfg.Cache.TTL, cfg.Cache.MaxPrincipals)
	models := cache.New[authz.ModelKey, store.ModelLimits](cfg.Cache.TTL, cfg.Cache.MaxModelLimits)

	gs := grpc.NewServer()
	authv3.RegisterAuthorizationServer(gs, authz.New(authz.Config{
		ClientIDClaims:    cfg.Auth.ClientIDClaims,
		AutoCreateBuckets: cfg.Auth.AutoCreateBuckets,
	}, st, principals, models))

	lis, err := net.Listen("tcp", cfg.Listen.GRPC)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.Listen.GRPC, err)
	}
	go func() { log.Fatal(gs.Serve(lis)) }()

	hs := &http.Server{
		Addr:              cfg.Listen.HTTP,
		Handler:           (&apikeys.Handler{Store: st}).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	log.Printf("gateway: settings from %s; ext_authz on %s, API keys on %s", source, cfg.Listen.GRPC, cfg.Listen.HTTP)
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	_ = hs.Shutdown(shutdown)
	gs.GracefulStop()
}

// loadConfig reads the GATEWAY_* environment variables and exits on an error.
func loadConfig() (config.Config, string) {
	cfg, set, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	// Names only: values may be secrets.
	source := "defaults"
	if len(set) > 0 {
		source += " + " + strings.Join(set, ", ")
	}
	return cfg, source
}
