// Package config reads llm-access's settings from ACCESS_* environment
// variables. Every setting has a default except ACCESS_DATABASE_URL.
package config

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Listen   Listen
	Database Database
	Auth     Auth
	Cache    Cache
	// How long to wait for in-flight requests on shutdown.
	ShutdownTimeout time.Duration `env:"ACCESS_SHUTDOWN_TIMEOUT"`
}

type Listen struct {
	GRPC string `env:"ACCESS_LISTEN_GRPC"` // ext_authz, called by Envoy
	HTTP string `env:"ACCESS_LISTEN_HTTP"` // API key endpoints, reached only through Envoy
}

type Database struct {
	URL      string `env:"ACCESS_DATABASE_URL"`
	MaxConns int32  `env:"ACCESS_DATABASE_MAX_CONNS"`
	// Sign in with a Microsoft Entra access token instead of a password (Azure
	// Database for PostgreSQL). The token is for the app's managed identity, or
	// the Azure CLI's sign-in on a developer machine.
	EntraAuth bool `env:"ACCESS_DATABASE_ENTRA_AUTH"`
}

type Auth struct {
	// JWT claims holding the OAuth2 client id; the first non-empty one is used.
	ClientIDClaims []string `env:"ACCESS_AUTH_CLIENT_ID_CLAIMS"`
	// Give users without a bucket mapping a personal bucket on first use.
	// When false, they are refused with 403.
	AutoCreateBuckets bool `env:"ACCESS_AUTH_AUTO_CREATE_BUCKETS"`
	// JWT claim with the caller's roles (Entra app roles): a list, or a
	// space-separated string.
	RolesClaim string `env:"ACCESS_AUTH_ROLES_CLAIM"`
	// Role value of administrators: the admin API (models, client applications,
	// limits, everyone's API keys).
	AdminRole string `env:"ACCESS_AUTH_ADMIN_ROLE"`
	// Role value of users who may manage their own API keys, for client
	// applications that allow self-service.
	UserRole string `env:"ACCESS_AUTH_USER_ROLE"`
}

type Cache struct {
	// How long identities, API key lookups and limits are cached. Revoked keys
	// and changed limits take effect within this time.
	TTL            time.Duration `env:"ACCESS_CACHE_TTL"`
	MaxPrincipals  int           `env:"ACCESS_CACHE_MAX_PRINCIPALS"`
	MaxModelLimits int           `env:"ACCESS_CACHE_MAX_MODEL_LIMITS"`
}

// Default is used for every variable that is not set.
func Default() Config {
	return Config{
		Listen:   Listen{GRPC: ":9001", HTTP: ":8080"},
		Database: Database{MaxConns: 10},
		Auth: Auth{
			ClientIDClaims:    []string{"client_id", "azp"},
			AutoCreateBuckets: true,
			RolesClaim:        "roles",
			AdminRole:         "Gateway.Admin",
			UserRole:          "Gateway.User",
		},
		Cache: Cache{
			TTL:            30 * time.Second,
			MaxPrincipals:  100_000,
			MaxModelLimits: 10_000,
		},
		ShutdownTimeout: 10 * time.Second,
	}
}

// Load reads the settings from the environment and returns the names of the
// variables that were set. Empty variables are ignored. Lists are comma-separated:
// ACCESS_AUTH_CLIENT_ID_CLAIMS=client_id,azp.
func Load() (Config, []string, error) {
	return load(os.LookupEnv)
}

func load(lookup func(string) (string, bool)) (Config, []string, error) {
	cfg := Default()
	var used []string
	var errs []error
	walk(reflect.ValueOf(&cfg).Elem(), func(name string, v reflect.Value) {
		s, ok := lookup(name)
		if s = strings.TrimSpace(s); !ok || s == "" {
			return
		}
		if err := setValue(v, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return
		}
		used = append(used, name)
	})
	if err := errors.Join(errs...); err != nil {
		return Config{}, nil, err
	}
	if err := cfg.validate(); err != nil {
		return Config{}, nil, err
	}
	return cfg, used, nil
}

// EnvNames lists every variable, in declaration order.
func EnvNames() []string {
	var names []string
	cfg := Default()
	walk(reflect.ValueOf(&cfg).Elem(), func(name string, _ reflect.Value) {
		names = append(names, name)
	})
	return names
}

var durationType = reflect.TypeOf(time.Duration(0))

// walk calls fn for every field with an env tag, descending into nested structs.
func walk(v reflect.Value, fn func(name string, v reflect.Value)) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := v.Field(i)
		if name := t.Field(i).Tag.Get("env"); name != "" {
			fn(name, f)
		} else if f.Kind() == reflect.Struct {
			walk(f, fn)
		}
	}
}

func setValue(v reflect.Value, s string) error {
	switch {
	case v.Type() == durationType:
		d, err := time.ParseDuration(s)
		if err != nil {
			return err
		}
		v.SetInt(int64(d))
	case v.Kind() == reflect.String:
		v.SetString(s)
	case v.Kind() == reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return fmt.Errorf("not a boolean: %q", s)
		}
		v.SetBool(b)
	case v.CanInt():
		n, err := strconv.ParseInt(s, 10, v.Type().Bits())
		if err != nil {
			return fmt.Errorf("not an integer: %q", s)
		}
		v.SetInt(n)
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
		var items []string
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				items = append(items, p)
			}
		}
		v.Set(reflect.ValueOf(items))
	default:
		return fmt.Errorf("unsupported setting type %s", v.Type())
	}
	return nil
}

func (c Config) validate() error {
	var errs []error
	if c.Listen.GRPC == "" || c.Listen.HTTP == "" {
		errs = append(errs, errors.New("ACCESS_LISTEN_GRPC and ACCESS_LISTEN_HTTP must not be empty"))
	}
	if c.Database.URL == "" {
		errs = append(errs, errors.New("ACCESS_DATABASE_URL is required"))
	}
	if c.Database.MaxConns < 1 {
		errs = append(errs, errors.New("ACCESS_DATABASE_MAX_CONNS must be at least 1"))
	}
	if len(c.Auth.ClientIDClaims) == 0 {
		errs = append(errs, errors.New("ACCESS_AUTH_CLIENT_ID_CLAIMS needs at least one claim"))
	}
	if c.Auth.AdminRole == c.Auth.UserRole {
		errs = append(errs, errors.New("ACCESS_AUTH_ADMIN_ROLE and ACCESS_AUTH_USER_ROLE must differ"))
	}
	if c.Cache.TTL <= 0 {
		errs = append(errs, errors.New("ACCESS_CACHE_TTL must be positive"))
	}
	if c.Cache.MaxPrincipals < 1 || c.Cache.MaxModelLimits < 1 {
		errs = append(errs, errors.New("ACCESS_CACHE_MAX_PRINCIPALS and ACCESS_CACHE_MAX_MODEL_LIMITS must be at least 1"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("ACCESS_SHUTDOWN_TIMEOUT must be positive"))
	}
	return errors.Join(errs...)
}
