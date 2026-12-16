package finops

import (
	"context"
	"database/sql"
)

// CreateTransferValidationSchema installs the ledger's schema in a trusted
// reference database used to validate transfer archives.
func CreateTransferValidationSchema(ctx context.Context, reference *sql.DB) error {
	_, err := reference.ExecContext(ctx, storeSchema)
	return err
}
