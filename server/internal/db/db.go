// Package db connects to PostgreSQL and upgrades the schema on startup.
package db

import (
	"embed"
	"fmt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"log"
)

//go:embed migrations/*.sql
var scripts embed.FS

func Open(url string) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(url), &gorm.Config{
		TranslateError: true,
		Logger:         logger.New(log.Default(), logger.Config{LogLevel: logger.Error, ParameterizedQueries: true, IgnoreRecordNotFoundError: true}),
	})
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := Migrate(db); err != nil {
		if pool, e := db.DB(); e == nil {
			_ = pool.Close()
		}
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return db, nil
}

// Migrate serializes concurrent startup and records each file atomically with its DDL.
func Migrate(db *gorm.DB) error {
	files, err := scripts.ReadDir("migrations")
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(77491128)`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
            version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`).Error; err != nil {
			return err
		}
		for _, file := range files {
			var applied bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=?)`, file.Name()).Scan(&applied).Error; err != nil {
				return err
			}
			if applied {
				continue
			}
			data, err := scripts.ReadFile("migrations/" + file.Name())
			if err != nil {
				return err
			}
			if err := tx.Exec(string(data)).Error; err != nil {
				return fmt.Errorf("%s: %w", file.Name(), err)
			}
			if err := tx.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, file.Name()).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
