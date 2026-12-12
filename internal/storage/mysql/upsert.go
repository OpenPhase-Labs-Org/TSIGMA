package mysql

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

// upsertAlias is the derived-table alias MySQL's upsert names the new rows by.
const upsertAlias = "tsigma_new"

// Upsert writes model - a pointer to one Bun model or to a slice of them -
// with one INSERT ... ON DUPLICATE KEY UPDATE: a row whose key collides with
// an existing row updates every non-key column of it, and any other row is
// inserted. MySQL and MariaDB detect the collision on the table's primary
// key and unique keys, not on named columns, so key must name the columns of
// such a key; every key name is checked against the model's columns, and
// the model shape is checked, before anything runs.
//
// MySQL names the new rows by a derived-table alias over Bun's
// VALUES ROW(...) (VALUES() is deprecated there, and a row alias cannot
// follow VALUES ROW); MariaDB has neither and uses VALUES(column).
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

	set := make([]*schema.Field, 0, len(table.Fields))
	for _, f := range table.Fields {
		if !slices.Contains(key, f.Name) {
			set = append(set, f)
		}
	}
	if len(set) == 0 {
		// Every column is a key column: a collision changes nothing.
		set = table.Fields
	}

	if d.dialect.engine == storage.MariaDB {
		q := db.NewInsert().Model(model).On("DUPLICATE KEY UPDATE").Returning("NULL")
		for _, f := range set {
			q = q.Set("? = VALUES(?)", f.SQLName, f.SQLName)
		}
		if _, err := q.Exec(ctx); err != nil {
			return fmt.Errorf("upsert %s: %w", table.Name, err)
		}
		return nil
	}

	cols := make([]string, 0, len(table.Fields))
	for _, f := range table.Fields {
		cols = append(cols, string(f.SQLName))
	}
	assign := make([]string, 0, len(set))
	for _, f := range set {
		c := string(f.SQLName)
		assign = append(assign, c+" = "+quoteIdent(upsertAlias)+"."+c)
	}
	list := strings.Join(cols, ", ")
	query := "INSERT INTO ? (" + list + ") SELECT * FROM (?) AS " + quoteIdent(upsertAlias) +
		" (" + list + ") ON DUPLICATE KEY UPDATE " + strings.Join(assign, ", ")
	if _, err := db.NewRaw(query, table.SQLName, db.NewValues(model)).Exec(ctx); err != nil {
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
