package media

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// nilDB fails every query; for tests that must never reach the database
type nilDB struct{}

var errNoDB = errors.New("no database in tests")

func (nilDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errNoDB
}
func (nilDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, errNoDB }
func (nilDB) QueryRow(context.Context, string, ...any) pgx.Row        { return errRow{} }

type errRow struct{}

func (errRow) Scan(...any) error { return errNoDB }
