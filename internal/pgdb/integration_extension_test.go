package pgdb

import (
	"context"
	"testing"
)

func TestExtensionStatusOnARealServer(t *testing.T) {
	db := mustProvision(t)
	for _, tc := range []struct {
		name                                 string
		installed, available, needsSuperuser bool
	}{
		{"plpgsql", true, true, false},   // in every database, trusted
		{"pgcrypto", false, true, false}, // available and trusted: the role can create it
		{"adminpack", false, true, true}, // available but not trusted: needs a superuser
		{"no_such_extension_zz", false, false, false},
		{"x'; DROP TABLE y; --", false, false, false}, // a hostile name is data, not SQL
	} {
		installed, available, needsSuperuser, err := db.ExtensionStatus(context.Background(), tc.name)
		if err != nil {
			t.Errorf("%q: %v", tc.name, err)
			continue
		}
		if installed != tc.installed || available != tc.available || needsSuperuser != tc.needsSuperuser {
			t.Errorf("%q: installed=%v available=%v needsSuperuser=%v, want %v %v %v",
				tc.name, installed, available, needsSuperuser, tc.installed, tc.available, tc.needsSuperuser)
		}
	}
}

func TestExtensionStatusSeesAnExtensionInstalledInTheDatabase(t *testing.T) {
	db := mustProvision(t)
	ctx := context.Background()
	// Install it as the server's admin, the way a server image with the extension in template1
	// would have: a superuser created it, so it is installed but the role does not own it.
	adminToDB, err := withDatabase(adminDSN(t), db.Name())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := connect(ctx, adminToDB)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	if _, err := conn.Exec(ctx, "CREATE EXTENSION adminpack"); err != nil {
		t.Fatal(err)
	}
	installed, available, _, err := db.ExtensionStatus(ctx, "adminpack")
	if err != nil {
		t.Fatal(err)
	}
	if !installed || !available {
		t.Errorf("installed=%v available=%v, want both true", installed, available)
	}
}
