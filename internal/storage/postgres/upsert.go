package postgres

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

// Upsert inserts model - a pointer to one Bun model or to a slice of them -
// with INSERT ... ON CONFLICT (key) DO UPDATE, setting every non-key column
// from EXCLUDED. Bun's own bare DO UPDATE sets only the non-primary-key
// columns, which is wrong when key is not the primary key, so every SET is
// written explicitly. The model shape and every key name are checked
// against the model's columns before anything runs.
func (d *Driver) Upsert(ctx context.Context, db bun.IDB, model any, key []string) error {
	table, err := upsertTable(db.Dialect(), model)
	if err != nil {
		return err
	}
	if len(key) == 0 {
		return fmt.Errorf("%w: upsert: empty key", storage.ErrInvalidIdentifier)
	}
	keyArgs := make([]any, 0, len(key))
	for _, k := range key {
		if err := validIdents(k); err != nil {
			return fmt.Errorf("upsert key: %w", err)
		}
		if !table.HasField(k) {
			return fmt.Errorf("%w: upsert key %q is not a column of %s", storage.ErrInvalidIdentifier, k, table.Name)
		}
		keyArgs = append(keyArgs, bun.Ident(k))
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(key)), ", ")

	q := db.NewInsert().Model(model)
	var set int
	for _, f := range table.Fields {
		if slices.Contains(key, f.Name) {
			continue
		}
		q = q.Set("? = EXCLUDED.?", bun.Ident(f.Name), bun.Ident(f.Name))
		set++
	}
	if set == 0 {
		q = q.On("CONFLICT ("+placeholders+") DO NOTHING", keyArgs...)
	} else {
		q = q.On("CONFLICT ("+placeholders+") DO UPDATE", keyArgs...)
	}
	if _, err := q.Exec(ctx); err != nil {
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
