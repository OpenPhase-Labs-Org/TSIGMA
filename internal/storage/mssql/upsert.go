package mssql

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Upsert writes model - a pointer to one Bun model or to a slice of them -
// with one MERGE: the rows are the source (Bun renders them as VALUES), a
// source row whose key matches a target row updates every non-key column,
// and any other source row is inserted. HOLDLOCK keeps two concurrent
// upserts of the same new key from both inserting. The model shape and
// every key name are checked against the model's columns before anything
// runs.
func (d *Driver) Upsert(ctx context.Context, db bun.IDB, model any, key []string) error {
	table, err := upsertTable(db.Dialect(), model)
	if err != nil {
		return err
	}
	if len(key) == 0 {
		return fmt.Errorf("%w: upsert: empty key", storage.ErrInvalidIdentifier)
	}
	for _, k := range key {
		if err := validIdents(k); err != nil {
			return fmt.Errorf("upsert key: %w", err)
		}
		if !table.HasField(k) {
			return fmt.Errorf("%w: upsert key %q is not a column of %s", storage.ErrInvalidIdentifier, k, table.Name)
		}
	}

	cols := make([]string, 0, len(table.Fields))
	srcCols := make([]string, 0, len(table.Fields))
	var on, set []string
	for _, f := range table.Fields {
		c := string(f.SQLName)
		cols = append(cols, c)
		srcCols = append(srcCols, "[src]."+c)
		if slices.Contains(key, f.Name) {
			on = append(on, "[tgt]."+c+" = [src]."+c)
			continue
		}
		set = append(set, "[tgt]."+c+" = [src]."+c)
	}

	var q strings.Builder
	q.WriteString("MERGE INTO ? WITH (HOLDLOCK) AS [tgt] USING (?) AS [src] (")
	q.WriteString(strings.Join(cols, ", "))
	q.WriteString(") ON ")
	q.WriteString(strings.Join(on, " AND "))
	if len(set) > 0 {
		q.WriteString(" WHEN MATCHED THEN UPDATE SET ")
		q.WriteString(strings.Join(set, ", "))
	}
	q.WriteString(" WHEN NOT MATCHED THEN INSERT (")
	q.WriteString(strings.Join(cols, ", "))
	q.WriteString(") VALUES (")
	q.WriteString(strings.Join(srcCols, ", "))
	q.WriteString(");")

	if _, err := db.NewRaw(q.String(), table.SQLName, db.NewValues(model)).Exec(ctx); err != nil {
		return fmt.Errorf("upsert %s: %w", table.Name, err)
	}
	return nil
}

// upsertTable returns the Bun table of model, which must be a non-nil
// pointer to a struct or to a slice of structs (or of struct pointers).
// Tables().Get panics on any other type, so the shape is checked first.
func upsertTable(dialect schema.Dialect, model any) (*schema.Table, error) {
	v := reflect.ValueOf(model)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return nil, fmt.Errorf("%w: upsert model %T is not a non-nil pointer", storage.ErrUnsupported, model)
	}
	typ := v.Type().Elem()
	if typ.Kind() == reflect.Slice {
		typ = typ.Elem()
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
	}
	if typ.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%w: upsert model %T is not a pointer to a struct or a slice of structs", storage.ErrUnsupported, model)
	}
	return dialect.Tables().Get(typ), nil
}
