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
	cfg, used, err := load(env(map[string]string{"ACCESS_DATABASE_URL": "postgres://db/gw"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Database.URL = "postgres://db/gw"
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %+v\nwant %+v", cfg, want)
	}
	if !slices.Equal(used, []string{"ACCESS_DATABASE_URL"}) {
		t.Fatalf("used = %v", used)
	}
}

func TestEverySettingFromEnvironment(t *testing.T) {
	cfg, used, err := load(env(map[string]string{
		"ACCESS_LISTEN_GRPC":              ":7000",
		"ACCESS_LISTEN_HTTP":              ":7001",
		"ACCESS_DATABASE_URL":             "postgres://db/gw",
		"ACCESS_DATABASE_MAX_CONNS":       "25",
		"ACCESS_DATABASE_ENTRA_AUTH":      "true",
		"ACCESS_AUTH_CLIENT_ID_CLAIMS":    " azp , appid ,",
		"ACCESS_AUTH_AUTO_CREATE_BUCKETS": "false",
		"ACCESS_AUTH_ROLES_CLAIM":         "groups",
		"ACCESS_AUTH_ADMIN_ROLE":          "llm-admins",
		"ACCESS_AUTH_USER_ROLE":           "llm-users",
		"ACCESS_CACHE_TTL":                "2s",
		"ACCESS_CACHE_MAX_PRINCIPALS":     "10",
		"ACCESS_CACHE_MAX_MODEL_LIMITS":   "20",
		"ACCESS_SHUTDOWN_TIMEOUT":         "1m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Listen:   Listen{GRPC: ":7000", HTTP: ":7001"},
		Database: Database{URL: "postgres://db/gw", MaxConns: 25, EntraAuth: true},
		Auth: Auth{
			ClientIDClaims: []string{"azp", "appid"}, AutoCreateBuckets: false,
			RolesClaim: "groups", AdminRole: "llm-admins", UserRole: "llm-users",
		},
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
		"ACCESS_DATABASE_URL": "postgres://db/gw",
		"ACCESS_CACHE_TTL":    "  ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.TTL != Default().Cache.TTL || slices.Contains(used, "ACCESS_CACHE_TTL") {
		t.Fatalf("cache ttl = %v, used = %v", cfg.Cache.TTL, used)
	}
}

func TestEnvNames(t *testing.T) {
	want := []string{
		"ACCESS_LISTEN_GRPC", "ACCESS_LISTEN_HTTP",
		"ACCESS_DATABASE_URL", "ACCESS_DATABASE_MAX_CONNS", "ACCESS_DATABASE_ENTRA_AUTH",
		"ACCESS_AUTH_CLIENT_ID_CLAIMS", "ACCESS_AUTH_AUTO_CREATE_BUCKETS",
		"ACCESS_AUTH_ROLES_CLAIM", "ACCESS_AUTH_ADMIN_ROLE", "ACCESS_AUTH_USER_ROLE",
		"ACCESS_CACHE_TTL", "ACCESS_CACHE_MAX_PRINCIPALS", "ACCESS_CACHE_MAX_MODEL_LIMITS",
		"ACCESS_SHUTDOWN_TIMEOUT",
	}
	if got := EnvNames(); !slices.Equal(got, want) {
		t.Fatalf("EnvNames() = %v\nwant %v", got, want)
	}
}

func TestErrors(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"no database url":  {},
		"bad integer":      {"ACCESS_DATABASE_MAX_CONNS": "many"},
		"bad boolean":      {"ACCESS_AUTH_AUTO_CREATE_BUCKETS": "perhaps"},
		"bad duration":     {"ACCESS_CACHE_TTL": "soon"},
		"zero cache size":  {"ACCESS_CACHE_MAX_PRINCIPALS": "0"},
		"negative timeout": {"ACCESS_SHUTDOWN_TIMEOUT": "-1s"},
		"only commas":      {"ACCESS_AUTH_CLIENT_ID_CLAIMS": ",,"},
		"same roles":       {"ACCESS_AUTH_ADMIN_ROLE": "x", "ACCESS_AUTH_USER_ROLE": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			if name != "no database url" {
				vars["ACCESS_DATABASE_URL"] = "postgres://db/gw"
			}
			_, _, err := load(env(vars))
			if err == nil {
				t.Fatal("expected an error")
			}
			for k := range vars {
				if k != "ACCESS_DATABASE_URL" && !strings.Contains(err.Error(), k) {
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
