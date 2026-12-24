package entra

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/jackc/pgx/v5/pgxpool"
)

type fakeCred struct {
	token  string
	err    error
	scopes []string
}

func (f *fakeCred) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	f.scopes = o.Scopes
	return azcore.AccessToken{Token: f.token, ExpiresOn: time.Now().Add(time.Hour)}, f.err
}

func TestTokenIsThePassword(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://id-llm-access@db.example:5432/access?sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}
	cred := &fakeCred{token: "eyJ0eXAi"}
	UseToken(cfg, cred)

	cc := cfg.ConnConfig.Copy()
	if err := cfg.BeforeConnect(context.Background(), cc); err != nil {
		t.Fatal(err)
	}
	if cc.Password != "eyJ0eXAi" || cc.User != "id-llm-access" {
		t.Fatalf("user %q password %q", cc.User, cc.Password)
	}
	if len(cred.scopes) != 1 || cred.scopes[0] != Scope {
		t.Fatalf("scopes = %v", cred.scopes)
	}
}

func TestTokenErrorFailsTheConnection(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://u@db.example/access")
	if err != nil {
		t.Fatal(err)
	}
	UseToken(cfg, &fakeCred{err: errors.New("no identity")})
	if err := cfg.BeforeConnect(context.Background(), cfg.ConnConfig.Copy()); err == nil {
		t.Fatal("expected an error")
	}
}
