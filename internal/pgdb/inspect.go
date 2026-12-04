package pgdb

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// ErrInvalidDSN means the admin DSN is not one kenshoo accepts: not a postgres:// URL with a
// host, or with a query parameter other than sslmode. It is a fixed error that never quotes the
// DSN, because a DSN holds a password.
var ErrInvalidDSN = errors.New("invalid admin DSN")

// AdminInfo is what a read-only look at the admin connection shows: the server's major version
// and the three role attributes that decide whether Provision can work.
type AdminInfo struct {
	ServerMajor int
	Superuser   bool
	CreateDB    bool
	CreateRole  bool
}

// Inspect connects with adminDSN and reads the server version and the attributes of the role it
// connected as. It runs one catalog query inside a read-only transaction, so the server itself
// refuses a write, and it changes nothing: no role, no database. It accepts exactly the DSNs
// Provision accepts, and unlike Provision it does not reject an old server: the caller says
// what to do about the version.
func Inspect(ctx context.Context, adminDSN string) (AdminInfo, error) {
	var info AdminInfo
	err := inReadOnlyTx(ctx, adminDSN, func(tx pgx.Tx) error {
		var err error
		info, err = readAdmin(ctx, tx)
		return err
	})
	return info, err
}

// inReadOnlyTx connects with adminDSN, opens a transaction the server will not let write, runs
// work in it and never commits. The DSN rules are Provision's.
func inReadOnlyTx(ctx context.Context, adminDSN string, work func(tx pgx.Tx) error) error {
	if _, err := withDatabase(adminDSN, "kenshoo_inspect"); err != nil {
		return ErrInvalidDSN
	}
	conn, err := connect(ctx, adminDSN)
	if err != nil {
		return fmt.Errorf("connect to the throwaway server: %w", err)
	}
	defer closeConn(conn)

	// There is no commit and no explicit rollback: the connection is closed on return, and the
	// server aborts a transaction that was never committed.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("start a read-only transaction: %w", err)
	}
	return work(tx)
}

// readAdmin reads the version and the connected role's attributes. Everything is read as text,
// the same way QueryScalar reads: it does not depend on how the driver decodes booleans.
func readAdmin(ctx context.Context, tx pgx.Tx) (AdminInfo, error) {
	var versionNum, super, createDB, createRole string
	err := tx.QueryRow(ctx, `SELECT current_setting('server_version_num'), rolsuper::text, rolcreatedb::text, rolcreaterole::text
		FROM pg_roles WHERE rolname = current_user`).Scan(&versionNum, &super, &createDB, &createRole)
	if err != nil {
		return AdminInfo{}, fmt.Errorf("read the admin role: %w", err)
	}
	num, err := strconv.Atoi(versionNum)
	if err != nil {
		return AdminInfo{}, fmt.Errorf("unexpected server_version_num %q", versionNum)
	}
	return AdminInfo{
		ServerMajor: num / 10000,
		Superuser:   super == "true",
		CreateDB:    createDB == "true",
		CreateRole:  createRole == "true",
	}, nil
}
