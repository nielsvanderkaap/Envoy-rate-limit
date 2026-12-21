// Package config reads the gateway service's settings from GATEWAY_* environment
// variables. Every setting has a default except GATEWAY_DATABASE_URL.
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
	ShutdownTimeout time.Duration `env:"GATEWAY_SHUTDOWN_TIMEOUT"`
}

type Listen struct {
	GRPC string `env:"GATEWAY_LISTEN_GRPC"` // ext_authz, called by Envoy
	HTTP string `env:"GATEWAY_LISTEN_HTTP"` // API key endpoints, reached only through Envoy
}

type Database struct {
	URL      string `env:"GATEWAY_DATABASE_URL"`
	MaxConns int32  `env:"GATEWAY_DATABASE_MAX_CONNS"`
}

type Auth struct {
	// JWT claims holding the OAuth2 client id; the first non-empty one is used.
	ClientIDClaims []string `env:"GATEWAY_AUTH_CLIENT_ID_CLAIMS"`
	// Give users without a bucket mapping a personal bucket on first use.
	// When false, they are refused with 403.
	AutoCreateBuckets bool `env:"GATEWAY_AUTH_AUTO_CREATE_BUCKETS"`
}

type Cache struct {
	// How long identities, API key lookups and limits are cached. Revoked keys
	// and changed limits take effect within this time.
	TTL            time.Duration `env:"GATEWAY_CACHE_TTL"`
	MaxPrincipals  int           `env:"GATEWAY_CACHE_MAX_PRINCIPALS"`
	MaxModelLimits int           `env:"GATEWAY_CACHE_MAX_MODEL_LIMITS"`
}

// Default is used for every variable that is not set.
func Default() Config {
	return Config{
		Listen:   Listen{GRPC: ":9001", HTTP: ":8080"},
		Database: Database{MaxConns: 10},
		Auth: Auth{
			ClientIDClaims:    []string{"client_id", "azp"},
			AutoCreateBuckets: true,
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
// GATEWAY_AUTH_CLIENT_ID_CLAIMS=client_id,azp.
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
		errs = append(errs, errors.New("GATEWAY_LISTEN_GRPC and GATEWAY_LISTEN_HTTP must not be empty"))
	}
	if c.Database.URL == "" {
		errs = append(errs, errors.New("GATEWAY_DATABASE_URL is required"))
	}
	if c.Database.MaxConns < 1 {
		errs = append(errs, errors.New("GATEWAY_DATABASE_MAX_CONNS must be at least 1"))
	}
	if len(c.Auth.ClientIDClaims) == 0 {
		errs = append(errs, errors.New("GATEWAY_AUTH_CLIENT_ID_CLAIMS needs at least one claim"))
	}
	if c.Cache.TTL <= 0 {
		errs = append(errs, errors.New("GATEWAY_CACHE_TTL must be positive"))
	}
	if c.Cache.MaxPrincipals < 1 || c.Cache.MaxModelLimits < 1 {
		errs = append(errs, errors.New("GATEWAY_CACHE_MAX_PRINCIPALS and GATEWAY_CACHE_MAX_MODEL_LIMITS must be at least 1"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("GATEWAY_SHUTDOWN_TIMEOUT must be positive"))
	}
	return errors.Join(errs...)
}
