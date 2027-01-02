package readindex

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// CheckTransferStore validates a staged archive against trusted SQLite DDL
// before the ordinary writable store opener can run any schema objects.
func CheckTransferStore(ctx context.Context, path string) error {
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", uri+"mode=ro&_pragma=trusted_schema(OFF)&_pragma=query_only(ON)")
	if err != nil {
		return err
	}
	defer db.Close()

	base, full, err := trustedTransferSchema(ctx)
	if err != nil {
		return err
	}
	actual, err := transferSchemaObjects(ctx, db)
	if err != nil {
		return err
	}
	if !maps.Equal(actual, base) && !maps.Equal(actual, full) {
		return errors.New("transfer database schema does not match the supported local store")
	}

	var version string
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil {
		return err
	}
	if version != strconv.Itoa(schemaVersion) {
		return errors.New("transfer database schema version is unsupported")
	}
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("transfer database integrity check failed")
	}
	return checkSealedTransferHistory(ctx, db)
}

func trustedTransferSchema(ctx context.Context) (base, full map[string]string, err error) {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, nil, err
	}
	defer reference.Close()
	reference.SetMaxOpenConns(1)
	for _, group := range [][]string{keptTables, rawTables, contractViews} {
		for _, statement := range group {
			if _, err := reference.ExecContext(ctx, statement); err != nil {
				return nil, nil, err
			}
		}
	}
	base, err = transferSchemaObjects(ctx, reference)
	if err != nil {
		return nil, nil, err
	}
	if err := finops.CreateTransferValidationSchema(ctx, reference); err != nil {
		return nil, nil, err
	}
	full, err = transferSchemaObjects(ctx, reference)
	return base, full, err
}

// Compare SQL token by token so SQLite's ALTER TABLE formatting does not
// make an upgraded store incompatible. Tokens inside literals are retained.
var transferSQLTokens = regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"|\x60(?:[^\x60]|\x60\x60)*\x60|\[[^\]]*\]|[[:alnum:]_]+|[^[:space:]]`)

func transferSchemaObjects(ctx context.Context, db *sql.DB) (map[string]string, error) {
	const maxObjects = 256
	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, sql FROM sqlite_schema LIMIT ?`, maxObjects+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	schema := map[string]string{}
	for rows.Next() {
		var kind, name, table string
		var ddl sql.NullString
		if err := rows.Scan(&kind, &name, &table, &ddl); err != nil {
			return nil, err
		}
		if len(schema) >= maxObjects || len(ddl.String) > 16<<10 || len(name) > 256 || len(table) > 256 {
			return nil, errors.New("transfer database schema exceeds validation bounds")
		}
		tokens := transferSQLTokens.FindAllString(ddl.String, -1)
		schema[kind+"\x00"+name+"\x00"+table] = strings.Join(tokens, "\x00")
	}
	return schema, rows.Err()
}
