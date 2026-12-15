package router

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"unsafe"

	"github.com/EmpiresHQ/tara-broker/store"
)

// deleteGrant removes one grant row with a raw statement, as if the owner had
// taken a grant away while a call was queued.
//
// The store writes a token's grants once, together with the token, and has no
// method that takes one back; this package may not add a method to another
// package's type (E2 is the contract). The row has to be removed through the
// store's own connection: broker.db is opened under an exclusive lock, so a
// second connection to the file is refused with SQLITE_BUSY. That connection is
// unexported, so this test-only hook reads it out of the field it is kept in.
func deleteGrant(s *store.Store, service, principalID, actorID string) error {
	conn, err := pinnedConn(s)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(context.Background(),
		`DELETE FROM grants WHERE service = ? AND principal_id = ? AND actor_id = ?`,
		service, principalID, actorID)
	return err
}

// clearGrantWrite removes write access from one grant row, as if the owner had
// edited the token while a call was queued.
func clearGrantWrite(s *store.Store, service, principalID, actorID string) error {
	conn, err := pinnedConn(s)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(context.Background(),
		`UPDATE grants SET write = 0 WHERE service = ? AND principal_id = ? AND actor_id = ?`,
		service, principalID, actorID)
	return err
}

// deleteGrantTool removes one tool row from a limited grant, as if the owner
// had edited the token while a call was queued.
func deleteGrantTool(s *store.Store, service, principalID, actorID, tool string) error {
	conn, err := pinnedConn(s)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(context.Background(),
		`DELETE FROM grant_tools WHERE service = ? AND principal_id = ? AND actor_id = ? AND tool = ?`,
		service, principalID, actorID, tool)
	return err
}

// pinnedConn is the store's one connection to broker.db. A store that no longer
// keeps it in a field named conn fails the test that uses this hook instead of
// panicking somewhere else: the name is the store's, and this file cannot ask
// it to change.
func pinnedConn(s *store.Store) (*sql.Conn, error) {
	field := reflect.ValueOf(s).Elem().FieldByName("conn")
	if !field.IsValid() || field.Kind() != reflect.Pointer {
		return nil, errors.New("the store keeps no connection in a field named conn")
	}
	conn := *(**sql.Conn)(unsafe.Pointer(field.UnsafeAddr()))
	if conn == nil {
		return nil, errors.New("the store's connection is nil")
	}
	return conn, nil
}
