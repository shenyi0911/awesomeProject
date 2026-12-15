package dao

import (
	"context"
	"errors"
	"fmt"

	"algorithm-platform/pkg/logger"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// OpenGORMDB opens the database through GORM and verifies connectivity. autoMigrate controls
// whether the schema is applied at startup; production deployments should disable it and use an
// external migration tool instead.
// The driver is selected from configuration ("postgres" or "mysql"); switching databases only
// changes this value and the DSN, not the repository code.
func OpenGORMDB(ctx context.Context, driver, dsn string, autoMigrate bool) (*gorm.DB, error) {
	if driver == "" {
		driver = "postgres"
	}
	if dsn == "" {
		return nil, errors.New("sql dsn is required")
	}

	var dialector gorm.Dialector
	switch driver {
	case "postgres":
		dialector = postgres.Open(dsn)
	case "mysql":
		dialector = mysql.Open(dsn)
	default:
		return nil, fmt.Errorf("unsupported sql driver: %s", driver)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		// Normalize driver-specific violations (e.g. unique key) into gorm.ErrDuplicatedKey.
		TranslateError: true,
		Logger:         gormlogger.Default.LogMode(gormlogger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("open gorm db failed: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("get sql db failed: %w", err)
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sql db failed: %w", err)
	}
	if autoMigrate {
		if err := migrateSchema(ctx, db); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("migrate schema failed: %w", err)
		}
	}
	return db, nil
}

// migrateSchema lets GORM create missing tables, columns and indexes for every model.
// Partial unique indexes (one active version / one draft per algorithm) cannot be expressed
// with GORM tags, so they are created explicitly on PostgreSQL; other dialects keep the
// application-level checks in the repository.
func migrateSchema(ctx context.Context, db *gorm.DB) error {
	if err := db.WithContext(ctx).AutoMigrate(
		&AlgorithmModel{},
		&VersionModel{},
		&VersionFileModel{},
		&ChangeLogModel{},
		&SessionModel{},
		&PlatformInstanceModel{},
	); err != nil {
		return err
	}
	if db.Dialector.Name() != "postgres" {
		return nil
	}
	partialIndexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_versions_active ON algorithm_versions(algorithm_id) WHERE is_active = TRUE`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_versions_one_active ON algorithm_versions(algorithm_id) WHERE is_active = TRUE`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_versions_one_draft ON algorithm_versions(algorithm_id) WHERE status = 'draft'`,
	}
	for _, stmt := range partialIndexes {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return fmt.Errorf("create partial index failed: %w", err)
		}
	}
	// Trigram indexes accelerate the fuzzy LIKE '%...%' searches on algorithm name/code and
	// version. pg_trgm may not be installable by a limited database role, so a missing extension
	// degrades to sequential scans instead of failing startup.
	if err := db.WithContext(ctx).Exec(`CREATE EXTENSION IF NOT EXISTS pg_trgm`).Error; err != nil {
		logger.Warn("pg_trgm extension unavailable; fuzzy search indexes skipped", "error", err)
		return nil
	}
	trgmIndexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_algorithms_name_lower_trgm ON algorithms USING gin (LOWER(name) gin_trgm_ops)`,
		`CREATE INDEX IF NOT EXISTS idx_algorithms_code_lower_trgm ON algorithms USING gin (LOWER(code) gin_trgm_ops)`,
		`CREATE INDEX IF NOT EXISTS idx_versions_version_lower_trgm ON algorithm_versions USING gin (LOWER(version) gin_trgm_ops)`,
	}
	for _, stmt := range trgmIndexes {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return fmt.Errorf("create trigram index failed: %w", err)
		}
	}
	return nil
}
