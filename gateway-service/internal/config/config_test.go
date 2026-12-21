package config

import (
	"bufio"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func env(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
}

func TestDefaultsNeedOnlyTheDatabaseURL(t *testing.T) {
	cfg, used, err := load(env(map[string]string{"GATEWAY_DATABASE_URL": "postgres://db/gw"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Database.URL = "postgres://db/gw"
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v\nwant %+v", cfg, want)
	}
	if !slices.Equal(used, []string{"GATEWAY_DATABASE_URL"}) {
		t.Fatalf("used = %v", used)
	}
}

func TestEverySettingFromEnvironment(t *testing.T) {
	cfg, used, err := load(env(map[string]string{
		"GATEWAY_LISTEN_GRPC":              ":7000",
		"GATEWAY_LISTEN_HTTP":              ":7001",
		"GATEWAY_DATABASE_URL":             "postgres://db/gw",
		"GATEWAY_DATABASE_MAX_CONNS":       "25",
		"GATEWAY_AUTH_CLIENT_ID_CLAIMS":    " azp , appid ,",
		"GATEWAY_AUTH_AUTO_CREATE_BUCKETS": "false",
		"GATEWAY_CACHE_TTL":                "2s",
		"GATEWAY_CACHE_MAX_PRINCIPALS":     "10",
		"GATEWAY_CACHE_MAX_MODEL_LIMITS":   "20",
		"GATEWAY_SHUTDOWN_TIMEOUT":         "1m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Listen:          Listen{GRPC: ":7000", HTTP: ":7001"},
		Database:        Database{URL: "postgres://db/gw", MaxConns: 25},
		Auth:            Auth{ClientIDClaims: []string{"azp", "appid"}, AutoCreateBuckets: false},
		Cache:           Cache{TTL: 2 * time.Second, MaxPrincipals: 10, MaxModelLimits: 20},
		ShutdownTimeout: time.Minute,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v\nwant %+v", cfg, want)
	}
	if len(used) != len(EnvNames()) {
		t.Fatalf("used = %v", used)
	}
}

func TestEmptyVariablesAreIgnored(t *testing.T) {
	cfg, used, err := load(env(map[string]string{
		"GATEWAY_DATABASE_URL": "postgres://db/gw",
		"GATEWAY_CACHE_TTL":    "  ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.TTL != Default().Cache.TTL || slices.Contains(used, "GATEWAY_CACHE_TTL") {
		t.Fatalf("cache ttl = %v, used = %v", cfg.Cache.TTL, used)
	}
}

func TestEnvNames(t *testing.T) {
	want := []string{
		"GATEWAY_LISTEN_GRPC", "GATEWAY_LISTEN_HTTP",
		"GATEWAY_DATABASE_URL", "GATEWAY_DATABASE_MAX_CONNS",
		"GATEWAY_AUTH_CLIENT_ID_CLAIMS", "GATEWAY_AUTH_AUTO_CREATE_BUCKETS",
		"GATEWAY_CACHE_TTL", "GATEWAY_CACHE_MAX_PRINCIPALS", "GATEWAY_CACHE_MAX_MODEL_LIMITS",
		"GATEWAY_SHUTDOWN_TIMEOUT",
	}
	if got := EnvNames(); !slices.Equal(got, want) {
		t.Fatalf("EnvNames() = %v\nwant %v", got, want)
	}
}

func TestErrors(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"no database url":  {},
		"bad integer":      {"GATEWAY_DATABASE_MAX_CONNS": "many"},
		"bad boolean":      {"GATEWAY_AUTH_AUTO_CREATE_BUCKETS": "perhaps"},
		"bad duration":     {"GATEWAY_CACHE_TTL": "soon"},
		"zero cache size":  {"GATEWAY_CACHE_MAX_PRINCIPALS": "0"},
		"negative timeout": {"GATEWAY_SHUTDOWN_TIMEOUT": "-1s"},
		"only commas":      {"GATEWAY_AUTH_CLIENT_ID_CLAIMS": ",,"},
	} {
		t.Run(name, func(t *testing.T) {
			if name != "no database url" {
				vars["GATEWAY_DATABASE_URL"] = "postgres://db/gw"
			}
			_, _, err := load(env(vars))
			if err == nil {
				t.Fatal("expected an error")
			}
			for k := range vars {
				if k != "GATEWAY_DATABASE_URL" && !strings.Contains(err.Error(), k) {
					t.Errorf("error should name %s: %v", k, err)
				}
			}
		})
	}
}

// .env.example documents every variable with its default; keep it in step.
func TestEnvExampleMatchesDefaults(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	vars := map[string]string{}
	var names []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		vars[k] = v
		names = append(names, k)
	}
	if !slices.Equal(names, EnvNames()) {
		t.Fatalf(".env.example lists %v\nwant %v", names, EnvNames())
	}
	cfg, _, err := load(env(vars))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Database.URL = cfg.Database.URL // the only variable without a default
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf(".env.example differs from Default():\n got %+v\nwant %+v", cfg, want)
	}
}
