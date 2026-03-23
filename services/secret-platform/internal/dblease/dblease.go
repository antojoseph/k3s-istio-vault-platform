package dblease

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Credentials struct {
	Username   string
	Password   string
	ValidUntil time.Time
}

type Provider func(context.Context) (Credentials, error)

type Config struct {
	Database      string
	Host          string
	Port          int
	SSLMode       string
	RefreshBefore time.Duration
	ConnectTimeout time.Duration
	Provider      Provider
}

type PoolManager struct {
	cfg Config

	mu         sync.RWMutex
	pool       *pgxpool.Pool
	validUntil time.Time
}

func NewPoolManager(cfg Config) *PoolManager {
	if cfg.SSLMode == "" {
		cfg.SSLMode = "disable"
	}
	if cfg.RefreshBefore <= 0 {
		cfg.RefreshBefore = 2 * time.Minute
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 5 * time.Second
	}
	return &PoolManager{cfg: cfg}
}

func (m *PoolManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pool != nil {
		m.pool.Close()
		m.pool = nil
	}
}

func (m *PoolManager) Pool(ctx context.Context) (*pgxpool.Pool, error) {
	m.mu.RLock()
	if m.pool != nil && time.Now().UTC().Add(m.cfg.RefreshBefore).Before(m.validUntil) {
		pool := m.pool
		m.mu.RUnlock()
		return pool, nil
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pool != nil && time.Now().UTC().Add(m.cfg.RefreshBefore).Before(m.validUntil) {
		return m.pool, nil
	}

	creds, err := m.cfg.Provider(ctx)
	if err != nil {
		return nil, err
	}

	config, err := pgxpool.ParseConfig(BuildDSN(m.cfg, creds))
	if err != nil {
		return nil, fmt.Errorf("parse postgres config: %w", err)
	}
	config.ConnConfig.ConnectTimeout = m.cfg.ConnectTimeout

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create postgres pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, m.cfg.ConnectTimeout)
	err = pool.Ping(pingCtx)
	cancel()
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	if m.pool != nil {
		m.pool.Close()
	}
	m.pool = pool
	m.validUntil = creds.ValidUntil.UTC()
	return pool, nil
}

func BuildDSN(cfg Config, creds Credentials) string {
	parts := []string{
		"dbname=" + quote(cfg.Database),
		"user=" + quote(creds.Username),
		"password=" + quote(creds.Password),
		"sslmode=" + quote(cfg.SSLMode),
	}
	if cfg.Host != "" {
		parts = append(parts, "host="+quote(cfg.Host))
	}
	if cfg.Port > 0 {
		parts = append(parts, "port="+quote(strconv.Itoa(cfg.Port)))
	}
	return strings.Join(parts, " ")
}

func quote(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `'`, `\'`)
	return "'" + value + "'"
}
