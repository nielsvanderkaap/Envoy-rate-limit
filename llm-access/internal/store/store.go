// Package store holds all PostgreSQL access: identities, API keys, limits and counters.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/llm-gateway/internal/limits"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrUnknownClient = errors.New("unknown client application")
	ErrNoBucket      = errors.New("no bucket for this user")
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Principal is who a request is counted against.
type Principal struct {
	BucketID    string
	ClientAppID string
	Subject     string // the user (JWT sub, or the creator of the API key)
	APIKeyID    string // set when authenticated with an API key
}

// ResolveOAuth maps (client_id, sub) to a bucket. When autoCreate is set and the
// user has no bucket yet, a personal bucket is created for them.
func (s *Store) ResolveOAuth(ctx context.Context, clientID, sub string, autoCreate bool) (Principal, error) {
	p := Principal{ClientAppID: clientID, Subject: sub}
	err := s.pool.QueryRow(ctx,
		`select bucket_id::text from bucket_members where client_app_id = $1 and subject = $2`,
		clientID, sub).Scan(&p.BucketID)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return p, err
	}

	var exists bool
	if err := s.pool.QueryRow(ctx,
		`select exists (select 1 from client_applications where id = $1)`, clientID).Scan(&exists); err != nil {
		return p, err
	}
	if !exists {
		return p, ErrUnknownClient
	}
	if !autoCreate {
		return p, ErrNoBucket
	}

	// Personal bucket. Concurrent first requests for the same user end up with the same row.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var bucketID string
		if err := tx.QueryRow(ctx, `
			insert into buckets (client_app_id, name) values ($1, $2)
			on conflict (client_app_id, name) do update set name = excluded.name
			returning id::text`, clientID, "user:"+sub).Scan(&bucketID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into bucket_members (client_app_id, subject, bucket_id) values ($1, $2, $3::text::uuid)
			on conflict do nothing`, clientID, sub, bucketID); err != nil {
			return err
		}
		return tx.QueryRow(ctx,
			`select bucket_id::text from bucket_members where client_app_id = $1 and subject = $2`,
			clientID, sub).Scan(&p.BucketID)
	})
	return p, err
}

// ResolveAPIKey finds the bucket of a valid (not revoked, not expired) API key.
func (s *Store) ResolveAPIKey(ctx context.Context, keyHash []byte) (Principal, error) {
	var p Principal
	err := s.pool.QueryRow(ctx, `
		select k.id::text, k.bucket_id::text, b.client_app_id, k.created_by
		  from api_keys k join buckets b on b.id = k.bucket_id
		 where k.key_hash = $1
		   and k.revoked_at is null
		   and (k.expires_at is null or k.expires_at > now())`, keyHash).
		Scan(&p.APIKeyID, &p.BucketID, &p.ClientAppID, &p.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	// At most one write per key per minute.
	_, _ = s.pool.Exec(ctx, `
		update api_keys set last_used_at = now()
		 where id = $1::text::uuid and (last_used_at is null or last_used_at < now() - interval '1 minute')`, p.APIKeyID)
	return p, nil
}

// ModelLimits are the limits of one client application for one model.
// Model is the row set they came from: the model itself, or "*". Empty when the
// model is not available to the application.
type ModelLimits struct {
	Model  string
	Limits []limits.Limit
}

func (s *Store) ModelLimits(ctx context.Context, clientAppID, model string) (ModelLimits, error) {
	rows, err := s.pool.Query(ctx, `
		select model, kind, amount from model_limits
		 where client_app_id = $1 and model in ($2, '*')`, clientAppID, model)
	if err != nil {
		return ModelLimits{}, err
	}
	byModel := map[string][]limits.Limit{}
	for rows.Next() {
		var m, kind string
		var amount int64
		if err := rows.Scan(&m, &kind, &amount); err != nil {
			return ModelLimits{}, err
		}
		k, ok := limits.ParseKind(kind)
		if !ok {
			continue
		}
		byModel[m] = append(byModel[m], limits.Limit{Kind: k, Amount: uint64(amount)})
	}
	if err := rows.Err(); err != nil {
		return ModelLimits{}, err
	}
	for _, m := range []string{model, "*"} {
		if ls, ok := byModel[m]; ok {
			return ModelLimits{Model: m, Limits: ls}, nil
		}
	}
	return ModelLimits{}, nil
}

// APIKey is the stored part of a key; the key itself is only shown once, at creation.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	BucketID   string     `json:"bucket_id"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

const apiKeyColumns = `id::text, name, prefix, bucket_id::text, created_at, expires_at, revoked_at, last_used_at`

func scanAPIKey(row pgx.Row) (APIKey, error) {
	var k APIKey
	err := row.Scan(&k.ID, &k.Name, &k.Prefix, &k.BucketID, &k.CreatedAt, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt)
	return k, err
}

func (s *Store) CreateAPIKey(ctx context.Context, bucketID, createdBy, name, prefix string, keyHash []byte, expiresAt *time.Time) (APIKey, error) {
	return scanAPIKey(s.pool.QueryRow(ctx, `
		insert into api_keys (bucket_id, created_by, name, prefix, key_hash, expires_at)
		values ($1::text::uuid, $2, $3, $4, $5, $6)
		returning `+apiKeyColumns, bucketID, createdBy, name, prefix, keyHash, expiresAt))
}

// ListAPIKeys returns the keys a user created for a bucket, newest first.
func (s *Store) ListAPIKeys(ctx context.Context, bucketID, createdBy string) ([]APIKey, error) {
	rows, err := s.pool.Query(ctx, `
		select `+apiKeyColumns+` from api_keys
		 where bucket_id = $1::text::uuid and created_by = $2
		 order by created_at desc`, bucketID, createdBy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// RevokeAPIKey revokes a key the user created. ErrNotFound if there is no such active key.
func (s *Store) RevokeAPIKey(ctx context.Context, id, bucketID, createdBy string) error {
	tag, err := s.pool.Exec(ctx, `
		update api_keys set revoked_at = now()
		 where id::text = $1 and bucket_id = $2::text::uuid and created_by = $3 and revoked_at is null`,
		id, bucketID, createdBy)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
