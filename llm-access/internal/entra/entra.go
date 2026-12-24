// Package entra signs in to Azure Database for PostgreSQL with a Microsoft Entra
// access token instead of a password.
package entra

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Scope of Azure Database for PostgreSQL (and MySQL) access tokens.
const Scope = "https://ossrdbms-aad.database.windows.net/.default"

// UseToken makes every new connection of the pool sign in with a fresh token
// as its password. The credential caches the token until shortly before it
// expires. The role in the connection URL must be the identity's PostgreSQL role.
func UseToken(cfg *pgxpool.Config, cred azcore.TokenCredential) {
	cfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{Scope}})
		if err != nil {
			return fmt.Errorf("entra token for PostgreSQL: %w", err)
		}
		cc.Password = tok.Token
		return nil
	}
}

// DefaultCredential is the app's managed identity on Azure, or the Azure CLI's
// sign-in on a developer machine.
func DefaultCredential() (azcore.TokenCredential, error) {
	return azidentity.NewDefaultAzureCredential(nil)
}
