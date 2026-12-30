package sqlite

import (
	_ "embed"
	"fmt"
)

const schemaVersion = 2

//go:embed migrations/001_initial.sql
var initialSchema string

//go:embed migrations/002_cache_cleanup.sql
var cacheCleanupSchema string

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	if version < 0 || version > schemaVersion {
		return fmt.Errorf("unsupported schema version %d", version)
	}
	if version == 0 {
		// Version 0 also includes databases created by the first release.
		if _, err := tx.Exec(initialSchema); err != nil {
			return err
		}
		version = 1
	}
	if version == 1 {
		if _, err := tx.Exec(cacheCleanupSchema); err != nil {
			return err
		}
		version = 2
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}
