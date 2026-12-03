package pgdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// availableSQL finds the version that CREATE EXTENSION would install (the default one) and
// whether it needs a superuser. pg_available_extension_versions has one row per version, so
// joining the default version keeps an old version's flags from deciding the answer. The
// trusted column exists since PostgreSQL 13, the oldest supported throwaway server.
const availableSQL = `SELECT v.superuser, v.trusted
FROM pg_available_extensions e
JOIN pg_available_extension_versions v ON v.name = e.name AND v.version = e.default_version
WHERE e.name = $1`

// ExtensionStatus tells whether the extension is already installed in the throwaway database
// (it came from template1), whether the server can install it, and whether installing it needs
// a superuser, which the one-off role is not. The name is passed as a query parameter, never
// pasted into the SQL. It runs as the one-off role in a read-only transaction.
func (d Database) ExtensionStatus(ctx context.Context, name string) (installed, available, needsSuperuser bool, err error) {
	conn, err := connect(ctx, d.dsn)
	if err != nil {
		return false, false, false, fmt.Errorf("connect to %s: %w", d.name, err)
	}
	defer closeConn(conn)

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, false, false, fmt.Errorf("begin read-only transaction: %w", err)
	}
	defer rollback(tx)

	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = $1)", name).Scan(&installed); err != nil {
		return false, false, false, safeQueryError(err)
	}
	var superuser, trusted bool
	switch err := tx.QueryRow(ctx, availableSQL, name).Scan(&superuser, &trusted); {
	case errors.Is(err, pgx.ErrNoRows):
		return installed, false, false, nil
	case err != nil:
		return false, false, false, safeQueryError(err)
	}
	return installed, true, superuser && !trusted, nil
}
