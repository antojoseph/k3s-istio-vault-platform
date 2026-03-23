package main

import (
	"context"
	"fmt"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/dblease"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newPostgresPoolManager(vault *vaultClient, database, host string, port int, sslMode, role string, refreshBefore time.Duration) *dblease.PoolManager {
	return dblease.NewPoolManager(dblease.Config{
		Database:      database,
		Host:          host,
		Port:          port,
		SSLMode:       sslMode,
		RefreshBefore: refreshBefore,
		Provider: func(ctx context.Context) (dblease.Credentials, error) {
			creds, err := vault.databaseCredentials(ctx, role)
			if err != nil {
				return dblease.Credentials{}, fmt.Errorf("fetch database credentials for role %s: %w", role, err)
			}
			return creds, nil
		},
	})
}

func createBootstrapDBPool(ctx context.Context, database, host string, port int, sslMode, username, password string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dblease.BuildDSN(dblease.Config{
		Database: database,
		Host:     host,
		Port:     port,
		SSLMode:  sslMode,
	}, dblease.Credentials{
		Username: username,
		Password: password,
	}))
	if err != nil {
		return nil, fmt.Errorf("parse bootstrap postgres config: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create bootstrap postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping bootstrap postgres: %w", err)
	}
	return pool, nil
}
