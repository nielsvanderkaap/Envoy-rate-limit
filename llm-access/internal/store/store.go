// Package store holds all PostgreSQL access: identities, API keys, models,
// client applications and their limits.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/llm-access/internal/limits"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrUnknownClient = errors.New("unknown client application")
	ErrUnknownModel  = errors.New("unknown model")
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
	Subject     string // the user (JWT sub, or the user an API key belongs to); empty for a client's API key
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
		bucketID, err := ensureBucket(ctx, tx, clientID, "user:"+sub)
		if err != nil {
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

// ClientBucketName is the bucket that a client application's own API keys count against.
const ClientBucketName = "client"

// ClientBucket returns the bucket of the client application's own API keys,
// creating it on first use.
func (s *Store) ClientBucket(ctx context.Context, clientID string) (string, error) {
	return ensureBucket(ctx, s.pool, clientID, ClientBucketName)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func ensureBucket(ctx context.Context, q querier, clientID, name string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `
		insert into buckets (client_app_id, name) values ($1, $2)
		on conflict (client_app_id, name) do update set name = excluded.name
		returning id::text`, clientID, name).Scan(&id)
	return id, err
}

// ResolveAPIKey finds the bucket of a valid (not revoked, not expired) API key.
func (s *Store) ResolveAPIKey(ctx context.Context, keyHash []byte) (Principal, error) {
	var p Principal
	err := s.pool.QueryRow(ctx, `
		select k.id::text, k.bucket_id::text, b.client_app_id, coalesce(k.subject, '')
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

// Limit scopes in model_limits.
const (
	ScopeBucket = "bucket" // each bucket of the client application
	ScopeClient = "client" // all buckets of the client application together
)

// ModelAccess is what one client application may do with one model, and the
// limits that apply.
type ModelAccess struct {
	Registered bool // the model is in the models table
	Enabled    bool
	// Global are the model's limits for all client applications together.
	Global []limits.Limit
	// Bucket and Client are the client application's limits per bucket and for all
	// its buckets together. Each scope takes the model's own rows, or else the '*'
	// rows; BucketModel and ClientModel name that row set ("" when there is none).
	BucketModel string
	Bucket      []limits.Limit
	ClientModel string
	Client      []limits.Limit
}

// ClientAllowed reports whether the client application has limits for the model,
// its own or '*', in either scope.
func (a ModelAccess) ClientAllowed() bool { return a.BucketModel != "" || a.ClientModel != "" }

type limitRow struct {
	Model, Scope, Kind string
	Amount             int64
}

func (s *Store) ModelAccess(ctx context.Context, clientAppID, model string) (ModelAccess, error) {
	var a ModelAccess
	var global *int64
	err := s.pool.QueryRow(ctx,
		`select enabled, monthly_token_limit from models where id = $1`, model).Scan(&a.Enabled, &global)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	a.Registered = true
	if global != nil {
		a.Global = []limits.Limit{{Kind: limits.Tokens, Amount: uint64(*global)}}
	}

	rows, _ := s.pool.Query(ctx, `
		select model, scope, kind, amount from model_limits
		 where client_app_id = $1 and model in ($2, '*')`, clientAppID, model)
	lr, err := pgx.CollectRows(rows, pgx.RowToStructByPos[limitRow])
	if err != nil {
		return a, err
	}
	a.BucketModel, a.Bucket = pickLimits(lr, model, ScopeBucket)
	a.ClientModel, a.Client = pickLimits(lr, model, ScopeClient)
	return a, nil
}

// pickLimits returns the limits of one scope: the model's own rows, or else the '*' rows.
func pickLimits(rows []limitRow, model, scope string) (string, []limits.Limit) {
	byModel := map[string][]limits.Limit{}
	for _, r := range rows {
		k, ok := limits.ParseKind(r.Kind)
		if r.Scope != scope || !ok {
			continue
		}
		byModel[r.Model] = append(byModel[r.Model], limits.Limit{Kind: k, Amount: uint64(r.Amount)})
	}
	for _, m := range []string{model, "*"} {
		if ls, ok := byModel[m]; ok {
			return m, ls
		}
	}
	return "", nil
}

// --- Models -------------------------------------------------------------------

type Model struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	// Tokens per calendar month for all client applications together; nil = no limit.
	MonthlyTokenLimit *int64    `json:"monthly_token_limit"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

const modelColumns = `id, description, enabled, monthly_token_limit, created_at, updated_at`

func (s *Store) Models(ctx context.Context) ([]Model, error) {
	rows, _ := s.pool.Query(ctx, `select `+modelColumns+` from models order by id`)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Model])
}

func (s *Store) Model(ctx context.Context, id string) (Model, error) {
	rows, _ := s.pool.Query(ctx, `select `+modelColumns+` from models where id = $1`, id)
	return collectOne(rows, pgx.RowToStructByPos[Model])
}

// PutModel creates or updates a model. created reports whether it is new.
func (s *Store) PutModel(ctx context.Context, m Model) (_ Model, created bool, err error) {
	err = s.pool.QueryRow(ctx, `
		insert into models (id, description, enabled, monthly_token_limit) values ($1, $2, $3, $4)
		on conflict (id) do update set description = excluded.description, enabled = excluded.enabled,
		       monthly_token_limit = excluded.monthly_token_limit, updated_at = now()
		returning `+modelColumns+`, xmax = 0`, m.ID, m.Description, m.Enabled, m.MonthlyTokenLimit).
		Scan(&m.ID, &m.Description, &m.Enabled, &m.MonthlyTokenLimit, &m.CreatedAt, &m.UpdatedAt, &created)
	return m, created, err
}

// DeleteModel removes a model and every client application's limits for it.
func (s *Store) DeleteModel(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from model_limits where model = $1`, id); err != nil {
			return err
		}
		return affected(tx.Exec(ctx, `delete from models where id = $1`, id))
	})
}

// --- Client applications ------------------------------------------------------

type ClientApp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Users with the user role may manage their own API keys for this client.
	SelfService bool      `json:"self_service"`
	CreatedAt   time.Time `json:"created_at"`
}

const clientColumns = `id, name, self_service, created_at`

func (s *Store) ClientApps(ctx context.Context) ([]ClientApp, error) {
	rows, _ := s.pool.Query(ctx, `select `+clientColumns+` from client_applications order by id`)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ClientApp])
}

func (s *Store) ClientApp(ctx context.Context, id string) (ClientApp, error) {
	rows, _ := s.pool.Query(ctx, `select `+clientColumns+` from client_applications where id = $1`, id)
	return collectOne(rows, pgx.RowToStructByPos[ClientApp])
}

// PutClientApp creates or updates a client application. created reports whether it is new.
func (s *Store) PutClientApp(ctx context.Context, c ClientApp) (_ ClientApp, created bool, err error) {
	err = s.pool.QueryRow(ctx, `
		insert into client_applications (id, name, self_service) values ($1, $2, $3)
		on conflict (id) do update set name = excluded.name, self_service = excluded.self_service
		returning `+clientColumns+`, xmax = 0`, c.ID, c.Name, c.SelfService).
		Scan(&c.ID, &c.Name, &c.SelfService, &c.CreatedAt, &created)
	return c, created, err
}

// DeleteClientApp removes a client application with its buckets, members, API keys
// and limits.
func (s *Store) DeleteClientApp(ctx context.Context, id string) error {
	return affected(s.pool.Exec(ctx, `delete from client_applications where id = $1`, id))
}

// --- Limits of a client application -------------------------------------------

// Amounts are monthly limits; nil means no limit of that kind.
type Amounts struct {
	Requests *int64 `json:"requests,omitempty"`
	Tokens   *int64 `json:"tokens,omitempty"`
}

func (a *Amounts) empty() bool { return a == nil || (a.Requests == nil && a.Tokens == nil) }

// ModelLimits are a client application's limits for one model, or for '*'.
type ModelLimits struct {
	Model  string   `json:"model"`
	Bucket *Amounts `json:"bucket,omitempty"` // per bucket
	Client *Amounts `json:"client,omitempty"` // all buckets together (tokens only)
}

func (s *Store) ClientLimits(ctx context.Context, clientID string) ([]ModelLimits, error) {
	rows, _ := s.pool.Query(ctx, `
		select model, scope, kind, amount from model_limits
		 where client_app_id = $1 order by model, scope, kind`, clientID)
	lr, err := pgx.CollectRows(rows, pgx.RowToStructByPos[limitRow])
	if err != nil {
		return nil, err
	}
	out := []ModelLimits{}
	for _, r := range lr {
		if len(out) == 0 || out[len(out)-1].Model != r.Model {
			out = append(out, ModelLimits{Model: r.Model})
		}
		ml := &out[len(out)-1]
		scope := &ml.Bucket
		if r.Scope == ScopeClient {
			scope = &ml.Client
		}
		if *scope == nil {
			*scope = &Amounts{}
		}
		amount := r.Amount
		switch r.Kind {
		case "requests":
			(*scope).Requests = &amount
		case "tokens":
			(*scope).Tokens = &amount
		}
	}
	return out, nil
}

// PutClientLimits replaces a client application's limits for one model (or '*').
// ErrUnknownClient or ErrUnknownModel when either isn't registered.
func (s *Store) PutClientLimits(ctx context.Context, clientID string, ml ModelLimits) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var clientOK, modelOK bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from client_applications where id = $1),
			       $2 = '*' or exists (select 1 from models where id = $2)`, clientID, ml.Model).
			Scan(&clientOK, &modelOK); err != nil {
			return err
		}
		switch {
		case !clientOK:
			return ErrUnknownClient
		case !modelOK:
			return ErrUnknownModel
		}
		if _, err := tx.Exec(ctx,
			`delete from model_limits where client_app_id = $1 and model = $2`, clientID, ml.Model); err != nil {
			return err
		}
		for scope, a := range map[string]*Amounts{ScopeBucket: ml.Bucket, ScopeClient: ml.Client} {
			if a.empty() {
				continue
			}
			for kind, amount := range map[string]*int64{"requests": a.Requests, "tokens": a.Tokens} {
				if amount == nil {
					continue
				}
				if _, err := tx.Exec(ctx, `
					insert into model_limits (client_app_id, model, scope, kind, amount)
					values ($1, $2, $3, $4, $5)`, clientID, ml.Model, scope, kind, *amount); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// DeleteClientLimits removes a client application's limits for one model, which
// takes the model away from it (unless '*' limits cover it).
func (s *Store) DeleteClientLimits(ctx context.Context, clientID, model string) error {
	return affected(s.pool.Exec(ctx,
		`delete from model_limits where client_app_id = $1 and model = $2`, clientID, model))
}

// --- API keys -----------------------------------------------------------------

// APIKey is the stored part of a key; the key itself is only shown once, at creation.
type APIKey struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Prefix      string `json:"prefix"`
	ClientAppID string `json:"client_app_id"`
	BucketID    string `json:"bucket_id"`
	// Subject is the user the key belongs to; empty for a key of the client application.
	Subject    string     `json:"subject,omitempty"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

const apiKeyColumns = `k.id::text, k.name, k.prefix, b.client_app_id, k.bucket_id::text,
	coalesce(k.subject, ''), k.created_by, k.created_at, k.expires_at, k.revoked_at, k.last_used_at`

// NewAPIKey is a key to store. Subject is empty for a key of the client application.
type NewAPIKey struct {
	BucketID, Subject, CreatedBy, Name, Prefix string
	Hash                                       []byte
	ExpiresAt                                  *time.Time
}

func (s *Store) CreateAPIKey(ctx context.Context, n NewAPIKey) (APIKey, error) {
	var subject *string
	if n.Subject != "" {
		subject = &n.Subject
	}
	rows, _ := s.pool.Query(ctx, `
		with k as (
			insert into api_keys (bucket_id, subject, created_by, name, prefix, key_hash, expires_at)
			values ($1::text::uuid, $2, $3, $4, $5, $6, $7)
			returning *)
		select `+apiKeyColumns+` from k join buckets b on b.id = k.bucket_id`,
		n.BucketID, subject, n.CreatedBy, n.Name, n.Prefix, n.Hash, n.ExpiresAt)
	return collectOne(rows, pgx.RowToStructByPos[APIKey])
}

// ListAPIKeys returns a user's keys in a bucket, newest first: the ones they
// created and the ones an administrator created for them.
func (s *Store) ListAPIKeys(ctx context.Context, bucketID, subject string) ([]APIKey, error) {
	rows, _ := s.pool.Query(ctx, `
		select `+apiKeyColumns+` from api_keys k join buckets b on b.id = k.bucket_id
		 where k.bucket_id = $1::text::uuid and k.subject = $2
		 order by k.created_at desc`, bucketID, subject)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
}

// RevokeAPIKey revokes one of a user's keys. ErrNotFound if there is no such active key.
func (s *Store) RevokeAPIKey(ctx context.Context, id, bucketID, subject string) error {
	return affected(s.pool.Exec(ctx, `
		update api_keys set revoked_at = now()
		 where id::text = $1 and bucket_id = $2::text::uuid and subject = $3 and revoked_at is null`,
		id, bucketID, subject))
}

// KeyFilter narrows ClientAPIKeys. Zero values match everything.
type KeyFilter struct {
	Subject    string // only this user's keys
	ClientOnly bool   // only the client application's own keys
}

// ClientAPIKeys returns all API keys of a client application, newest first.
func (s *Store) ClientAPIKeys(ctx context.Context, clientID string, f KeyFilter) ([]APIKey, error) {
	rows, _ := s.pool.Query(ctx, `
		select `+apiKeyColumns+` from api_keys k join buckets b on b.id = k.bucket_id
		 where b.client_app_id = $1
		   and ($2 = '' or k.subject = $2)
		   and (not $3 or k.subject is null)
		 order by k.created_at desc`, clientID, f.Subject, f.ClientOnly)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
}

// RevokeClientAPIKey revokes any key of a client application. ErrNotFound if there
// is no such active key.
func (s *Store) RevokeClientAPIKey(ctx context.Context, clientID, id string) error {
	return affected(s.pool.Exec(ctx, `
		update api_keys k set revoked_at = now()
		  from buckets b
		 where b.id = k.bucket_id and b.client_app_id = $1 and k.id::text = $2 and k.revoked_at is null`,
		clientID, id))
}

// --- helpers ------------------------------------------------------------------

// collectOne returns the only row, or ErrNotFound.
func collectOne[T any](rows pgx.Rows, fn pgx.RowToFunc[T]) (T, error) {
	v, err := pgx.CollectExactlyOneRow(rows, fn)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// affected turns "no row changed" into ErrNotFound.
func affected(tag interface{ RowsAffected() int64 }, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
