// Command llm-access serves, for Envoy:
//   - gRPC: external authorization of LLM calls (OAuth2 + API keys), which also
//     returns the limits the Envoy rate limit server enforces
//   - HTTP: the admin API, with users' own API keys, and /v1/me (reached only
//     through Envoy). They authorize the caller themselves, from the access token
//     payload that Envoy's jwt_authn validated and forwards.
//
// Settings come from ACCESS_* environment variables (e.g. ACCESS_DATABASE_URL,
// ACCESS_CACHE_TTL=10s); see .env.example.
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

	"example.com/llm-access/internal/admin"
	"example.com/llm-access/internal/authz"
	"example.com/llm-access/internal/cache"
	"example.com/llm-access/internal/config"
	"example.com/llm-access/internal/entra"
	"example.com/llm-access/internal/identity"
	"example.com/llm-access/internal/me"
	"example.com/llm-access/internal/store"
)

func main() {
	cfg, source := loadConfig()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(cfg.Database.URL)
	if err != nil {
		log.Fatalf("ACCESS_DATABASE_URL: %v", err)
	}
	poolCfg.MaxConns = cfg.Database.MaxConns
	if cfg.Database.EntraAuth {
		cred, err := entra.DefaultCredential()
		if err != nil {
			log.Fatalf("ACCESS_DATABASE_ENTRA_AUTH: %v", err)
		}
		entra.UseToken(poolCfg, cred)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer pool.Close()
	st := store.New(pool)

	// Revoked keys and changed limits take effect within ACCESS_CACHE_TTL.
	principals := cache.New[string, store.Principal](cfg.Cache.TTL, cfg.Cache.MaxPrincipals)
	models := cache.New[authz.ModelKey, store.ModelAccess](cfg.Cache.TTL, cfg.Cache.MaxModelLimits)

	id := identity.Config{
		ClientIDClaims: cfg.Auth.ClientIDClaims,
		RolesClaim:     cfg.Auth.RolesClaim,
		AdminRole:      cfg.Auth.AdminRole,
		GroupsClaim:    cfg.Auth.GroupsClaim,
	}

	gs := grpc.NewServer()
	authv3.RegisterAuthorizationServer(gs, authz.New(id, st, principals, models))

	lis, err := net.Listen("tcp", cfg.Listen.GRPC)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.Listen.GRPC, err)
	}
	go func() { log.Fatal(gs.Serve(lis)) }()

	mux := http.NewServeMux()
	(&admin.Handler{Store: st, Identity: id}).Register(mux)
	(&me.Handler{Store: st, Identity: id}).Register(mux)
	hs := &http.Server{
		Addr:              cfg.Listen.HTTP,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	log.Printf("llm-access: settings from %s; ext_authz on %s, API keys and admin API on %s", source, cfg.Listen.GRPC, cfg.Listen.HTTP)
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	_ = hs.Shutdown(shutdown)
	gs.GracefulStop()
}

// loadConfig reads the ACCESS_* environment variables and exits on an error.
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
