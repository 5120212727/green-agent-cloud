// Package db wires the PostgreSQL connection and runs schema migration.
package db

import (
	"fmt"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
)

// Open connects to PostgreSQL and runs AutoMigrate for the domain models.
func Open(databaseURL string) (*gorm.DB, error) {
	gdb, err := gorm.Open(postgres.Open(databaseURL), &gorm.Config{})
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := gdb.AutoMigrate(&model.Task{}, &model.Run{}, &model.RunEvent{}); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return gdb, nil
}
