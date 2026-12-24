// Package store holds all PostgreSQL access: identities, API keys, models,
// client applications and their limits.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrUnknownClient = errors.New("unknown client application")
	ErrUnknownModel  = errors.New("unknown model")
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Principal is who a request is counted against.
type Principal struct {
	BucketID    string // BucketID(ClientAppID, Subject)
	ClientAppID string
	Subject     string // the user (JWT sub, or the user an API key belongs to); empty for a client's API key
	APIKeyID    string // set when authenticated with an API key
}

// BucketID is what usage is counted against: a user of a client application, or
// (subject "") the client application's own API keys. It isn't stored: it is the
// first 128 bits of a SHA-256 of the two, so the rate limit counters, x-gw-bucket
// and the access log carry a short id instead of the subject.
func BucketID(clientAppID, subject string) string {
	// The length prefix keeps (a:b, c) and (a, b:c) apart.
	in := fmt.Sprintf("client:%d:%s", len(clientAppID), clientAppID)
	if subject != "" {
		in = fmt.Sprintf("user:%d:%s:%s", len(clientAppID), clientAppID, subject)
	}
	sum := sha256.Sum256([]byte(in))
	return hex.EncodeToString(sum[:16])
}

// ResolveOAuth returns the principal of user sub of client application clientID.
// ErrUnknownClient when the client application isn't registered.
func (s *Store) ResolveOAuth(ctx context.Context, clientID, sub string) (Principal, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`select exists (select 1 from client_applications where id = $1)`, clientID).Scan(&exists); err != nil {
		return Principal{}, err
	}
	if !exists {
		return Principal{}, ErrUnknownClient
	}
	return Principal{BucketID: BucketID(clientID, sub), ClientAppID: clientID, Subject: sub}, nil
}

// ResolveAPIKey finds the principal of a valid (not revoked, not expired) API key.
func (s *Store) ResolveAPIKey(ctx context.Context, keyHash []byte) (Principal, error) {
	var p Principal
	err := s.pool.QueryRow(ctx, `
		select k.id::text, k.client_app_id, coalesce(k.subject, '')
		  from api_keys k
		 where k.key_hash = $1
		   and k.revoked_at is null
		   and (k.expires_at is null or k.expires_at > now())`, keyHash).
		Scan(&p.APIKeyID, &p.ClientAppID, &p.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.BucketID = BucketID(p.ClientAppID, p.Subject)
	// At most one write per key per minute.
	_, _ = s.pool.Exec(ctx, `
		update api_keys set last_used_at = now()
		 where id = $1::text::uuid and (last_used_at is null or last_used_at < now() - interval '1 minute')`, p.APIKeyID)
	return p, nil
}

// Budget is a monthly token budget, and the model_limits row it came from: the
// model itself, or "*" for the row covering every model.
type Budget struct {
	Model  string
	Tokens uint64
}

// ModelAccess is what one client application may do with one model, and the token
// budgets that apply. A nil budget is no limit of that kind.
type ModelAccess struct {
	Registered bool // the model is in the models table
	Enabled    bool
	Global     *uint64 // the model's tokens per month for all client applications together
	Bucket     *Budget // per bucket of the client application
	Client     *Budget // all buckets of the client application together
}

// ClientAllowed reports whether the client application has a budget for the model,
// its own or '*'.
func (a ModelAccess) ClientAllowed() bool { return a.Bucket != nil || a.Client != nil }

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
		g := uint64(*global)
		a.Global = &g
	}

	rows, _ := s.pool.Query(ctx, `
		select `+limitColumns+` from model_limits
		 where client_app_id = $1 and (model = $2 or model is null)`, clientAppID, model)
	ls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ModelLimits])
	if err != nil {
		return a, err
	}
	a.Bucket, a.Client = pickBudgets(ls, model)
	return a, nil
}

// pickBudgets takes each kind of budget from the model's own row, or else from the
// '*' row.
func pickBudgets(rows []ModelLimits, model string) (bucket, client *Budget) {
	pick := func(tokens func(ModelLimits) *int64) *Budget {
		for _, m := range []string{model, "*"} {
			for _, r := range rows {
				if t := tokens(r); r.Model == m && t != nil {
					return &Budget{Model: m, Tokens: uint64(*t)}
				}
			}
		}
		return nil
	}
	return pick(func(r ModelLimits) *int64 { return r.BucketTokens }),
		pick(func(r ModelLimits) *int64 { return r.ClientTokens })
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

// DeleteModel removes a model and, through the foreign key, every client
// application's limits for it.
func (s *Store) DeleteModel(ctx context.Context, id string) error {
	return affected(s.pool.Exec(ctx, `delete from models where id = $1`, id))
}

// --- Client applications ------------------------------------------------------

type ClientApp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Members of this group (a value of the access token's groups claim) may manage
	// their own API keys for this client. nil: no self-service.
	SelfServiceGroup *string   `json:"self_service_group"`
	CreatedAt        time.Time `json:"created_at"`
}

const clientColumns = `id, name, self_service_group, created_at`

func (s *Store) ClientApps(ctx context.Context) ([]ClientApp, error) {
	rows, _ := s.pool.Query(ctx, `select `+clientColumns+` from client_applications order by id`)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ClientApp])
}

// SelfServiceClientApps returns the client applications in which members of any of
// groups may manage their own API keys, by name.
func (s *Store) SelfServiceClientApps(ctx context.Context, groups []string) ([]ClientApp, error) {
	if len(groups) == 0 {
		return []ClientApp{}, nil
	}
	rows, _ := s.pool.Query(ctx, `select `+clientColumns+` from client_applications
		where self_service_group = any($1) order by name, id`, groups)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ClientApp])
}

func (s *Store) ClientApp(ctx context.Context, id string) (ClientApp, error) {
	rows, _ := s.pool.Query(ctx, `select `+clientColumns+` from client_applications where id = $1`, id)
	return collectOne(rows, pgx.RowToStructByPos[ClientApp])
}

// PutClientApp creates or updates a client application. created reports whether it is new.
func (s *Store) PutClientApp(ctx context.Context, c ClientApp) (_ ClientApp, created bool, err error) {
	err = s.pool.QueryRow(ctx, `
		insert into client_applications (id, name, self_service_group) values ($1, $2, $3)
		on conflict (id) do update set name = excluded.name, self_service_group = excluded.self_service_group
		returning `+clientColumns+`, xmax = 0`, c.ID, c.Name, c.SelfServiceGroup).
		Scan(&c.ID, &c.Name, &c.SelfServiceGroup, &c.CreatedAt, &created)
	return c, created, err
}

// DeleteClientApp removes a client application with its API keys and limits.
func (s *Store) DeleteClientApp(ctx context.Context, id string) error {
	return affected(s.pool.Exec(ctx, `delete from client_applications where id = $1`, id))
}

// --- Limits of a client application -------------------------------------------

// ModelLimits are a client application's monthly token budgets for one model, or
// for '*'. nil: no budget of that kind.
type ModelLimits struct {
	Model        string `json:"model"`
	BucketTokens *int64 `json:"bucket_tokens,omitempty"` // per bucket
	ClientTokens *int64 `json:"client_tokens,omitempty"` // all buckets together
}

// limitColumns read a model_limits row as ModelLimits: a null model is '*'.
const limitColumns = `coalesce(model, '*'), bucket_tokens, client_tokens`

func (s *Store) ClientLimits(ctx context.Context, clientID string) ([]ModelLimits, error) {
	rows, _ := s.pool.Query(ctx, `
		select `+limitColumns+` from model_limits
		 where client_app_id = $1 order by model nulls first`, clientID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ModelLimits])
}

// PutClientLimits replaces a client application's limits for one model (or '*').
// ErrUnknownClient or ErrUnknownModel when either isn't registered.
func (s *Store) PutClientLimits(ctx context.Context, clientID string, ml ModelLimits) error {
	_, err := s.pool.Exec(ctx, `
		insert into model_limits (client_app_id, model, bucket_tokens, client_tokens)
		values ($1, nullif($2, '*'), $3, $4)
		on conflict (client_app_id, model) do update
		   set bucket_tokens = excluded.bucket_tokens, client_tokens = excluded.client_tokens`,
		clientID, ml.Model, ml.BucketTokens, ml.ClientTokens)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" { // foreign_key_violation
		switch pgErr.ConstraintName {
		case "model_limits_client_app_id_fkey":
			return ErrUnknownClient
		case "model_limits_model_fkey":
			return ErrUnknownModel
		}
	}
	return err
}

// DeleteClientLimits removes a client application's limits for one model, which
// takes the model away from it (unless '*' limits cover it).
func (s *Store) DeleteClientLimits(ctx context.Context, clientID, model string) error {
	return affected(s.pool.Exec(ctx,
		`delete from model_limits where client_app_id = $1 and model is not distinct from nullif($2, '*')`,
		clientID, model))
}

// --- API keys -----------------------------------------------------------------

// APIKey is the stored part of a key; the key itself is only shown once, at creation.
type APIKey struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Prefix      string `json:"prefix"`
	ClientAppID string `json:"client_app_id"`
	// Subject is the user the key belongs to; empty for a key of the client application.
	Subject    string     `json:"subject,omitempty"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

const apiKeyColumns = `id::text, name, prefix, client_app_id, coalesce(subject, ''), created_by,
	created_at, expires_at, revoked_at, last_used_at`

// NewAPIKey is a key to store. Subject is empty for a key of the client application.
type NewAPIKey struct {
	ClientAppID, Subject, CreatedBy, Name, Prefix string
	Hash                                          []byte
	ExpiresAt                                     *time.Time
}

func (s *Store) CreateAPIKey(ctx context.Context, n NewAPIKey) (APIKey, error) {
	var subject *string
	if n.Subject != "" {
		subject = &n.Subject
	}
	rows, _ := s.pool.Query(ctx, `
		insert into api_keys (client_app_id, subject, created_by, name, prefix, key_hash, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		returning `+apiKeyColumns,
		n.ClientAppID, subject, n.CreatedBy, n.Name, n.Prefix, n.Hash, n.ExpiresAt)
	return collectOne(rows, pgx.RowToStructByPos[APIKey])
}

// KeyFilter narrows ClientAPIKeys. Zero values match everything.
type KeyFilter struct {
	Subject    string // only this user's keys
	ClientOnly bool   // only the client application's own keys
}

// ClientAPIKeys returns all API keys of a client application, newest first.
func (s *Store) ClientAPIKeys(ctx context.Context, clientID string, f KeyFilter) ([]APIKey, error) {
	rows, _ := s.pool.Query(ctx, `
		select `+apiKeyColumns+` from api_keys
		 where client_app_id = $1
		   and ($2 = '' or subject = $2)
		   and (not $3 or subject is null)
		 order by created_at desc`, clientID, f.Subject, f.ClientOnly)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
}

// RevokeAPIKey revokes a key of a client application; with subject, only if it is
// that user's. ErrNotFound if there is no such active key.
func (s *Store) RevokeAPIKey(ctx context.Context, clientID, id, subject string) error {
	return affected(s.pool.Exec(ctx, `
		update api_keys set revoked_at = now()
		 where client_app_id = $1 and id::text = $2 and ($3 = '' or subject = $3) and revoked_at is null`,
		clientID, id, subject))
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
