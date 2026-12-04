package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Criteria selects rows by column: every entry must match (AND).
//
//	database.Criteria{"author_id": 3}              author_id = 3
//	database.Criteria{"deleted_at": nil}           deleted_at IS NULL
//	database.Criteria{"status": []string{"a","b"}} status IN ('a', 'b')
//
// Keys are column names of the entity; an unknown column is an error, so a
// key can never smuggle SQL. Symfony: the $criteria array of findBy().
type Criteria map[string]any

// Direction is a sort direction.
type Direction string

const (
	// Asc sorts in ascending order.
	Asc Direction = "ASC"
	// Desc sorts in descending order.
	Desc Direction = "DESC"
)

type findOptions struct {
	order  []string
	limit  int
	offset int
	err    error
}

// FindOption refines FindBy, FindAll and FindOneBy.
type FindOption func(*findOptions)

// OrderBy sorts by a column of the entity. Several OrderBy apply in order.
// Symfony: the $orderBy argument of findBy().
func OrderBy(column string, direction Direction) FindOption {
	return func(o *findOptions) {
		if direction != Asc && direction != Desc {
			o.err = fmt.Errorf("database: invalid sort direction %q", direction)
			return
		}
		o.order = append(o.order, column+" "+string(direction))
	}
}

// Limit caps the number of rows returned.
func Limit(n int) FindOption {
	return func(o *findOptions) {
		if n < 0 {
			o.err = fmt.Errorf("database: the limit cannot be negative, got %d", n)
		}
		o.limit = n
	}
}

// Offset skips the first rows.
func Offset(n int) FindOption {
	return func(o *findOptions) {
		if n < 0 {
			o.err = fmt.Errorf("database: the offset cannot be negative, got %d", n)
		}
		o.offset = n
	}
}

// Repository reads and writes the entities of type T in one table. It is
// safe for concurrent use. Symfony: EntityRepository, together with the
// persist/flush part of the EntityManager.
//
// Embed it in the repository of the application to add query methods:
//
//	type PostRepository struct {
//		*database.Repository[entity.Post]
//	}
//
//	func (r *PostRepository) FindPublished(ctx context.Context) ([]*entity.Post, error) {
//		return r.FindWhere(ctx, "published = ? ORDER BY created_at DESC", true)
//	}
type Repository[T any] struct {
	db      *DB
	table   string
	mapping *entity
}

// NewRepository returns the repository of T stored in table. It fails when
// T cannot be mapped — an unsupported field type, an invalid column name —
// so the mistake surfaces when the application starts.
func NewRepository[T any](db *DB, table string) (*Repository[T], error) {
	if db == nil {
		return nil, errors.New("database: NewRepository needs a database")
	}
	for _, part := range strings.Split(table, ".") {
		if err := checkIdentifier("table", part); err != nil {
			return nil, err
		}
	}
	mapping, err := mappingOf(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	return &Repository[T]{db: db, table: table, mapping: mapping}, nil
}

// DB returns the database of the repository.
func (r *Repository[T]) DB() *DB { return r.db }

// Table returns the table of the repository.
func (r *Repository[T]) Table() string { return r.table }

// Columns returns the mapped columns, in field order.
func (r *Repository[T]) Columns() []string { return r.mapping.columnNames() }

func (r *Repository[T]) selectSQL() string {
	d := r.db.dialect
	quoted := make([]string, len(r.mapping.columns))
	for i, c := range r.mapping.columns {
		quoted[i] = d.quote(c.name)
	}
	return "SELECT " + strings.Join(quoted, ", ") + " FROM " + d.quote(r.table)
}

func (r *Repository[T]) primaryKey() (column, error) {
	if r.mapping.pk < 0 {
		return column{}, fmt.Errorf("database: %s has no primary key: name an integer field ID or tag a field `db:\"…,pk\"`", r.mapping.typ)
	}
	return r.mapping.columns[r.mapping.pk], nil
}

// where builds the WHERE clause of criteria. Keys are sorted so the SQL is
// deterministic.
func (r *Repository[T]) where(criteria Criteria) (string, []any, error) {
	if len(criteria) == 0 {
		return "", nil, nil
	}
	names := make([]string, 0, len(criteria))
	for name := range criteria {
		if _, known := r.mapping.byName[name]; !known {
			return "", nil, fmt.Errorf("database: %s has no column %q (columns: %s)", r.mapping.typ, name, strings.Join(r.Columns(), ", "))
		}
		names = append(names, name)
	}
	sort.Strings(names)

	d := r.db.dialect
	conditions := make([]string, 0, len(names))
	var args []any
	for _, name := range names {
		value := criteria[name]
		rv := reflect.ValueOf(value)
		switch {
		case value == nil || (rv.Kind() == reflect.Pointer && rv.IsNil()):
			conditions = append(conditions, d.quote(name)+" IS NULL")
		case (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array) && rv.Type().Elem().Kind() != reflect.Uint8:
			if rv.Len() == 0 {
				// IN () matches nothing, and is not valid SQL.
				conditions = append(conditions, "1 = 0")
				continue
			}
			marks := make([]string, rv.Len())
			for i := range marks {
				marks[i] = "?"
				args = append(args, rv.Index(i).Interface())
			}
			conditions = append(conditions, d.quote(name)+" IN ("+strings.Join(marks, ", ")+")")
		default:
			conditions = append(conditions, d.quote(name)+" = ?")
			args = append(args, value)
		}
	}
	return " WHERE " + strings.Join(conditions, " AND "), args, nil
}

func (r *Repository[T]) tail(opts []FindOption) (string, error) {
	o := findOptions{}
	for _, opt := range opts {
		opt(&o)
	}
	if o.err != nil {
		return "", o.err
	}
	var sb strings.Builder
	for i, order := range o.order {
		name, direction, _ := strings.Cut(order, " ")
		if _, known := r.mapping.byName[name]; !known {
			return "", fmt.Errorf("database: cannot sort %s by %q: no such column", r.mapping.typ, name)
		}
		if i == 0 {
			sb.WriteString(" ORDER BY ")
		} else {
			sb.WriteString(", ")
		}
		sb.WriteString(r.db.dialect.quote(name) + " " + direction)
	}
	sb.WriteString(r.db.dialect.limitClause(o.limit, o.offset))
	return sb.String(), nil
}

func (r *Repository[T]) query(ctx context.Context, query string, args ...any) ([]*T, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("database: cannot query %s: %w", r.table, err)
	}
	defer rows.Close()

	all := make([]int, len(r.mapping.columns))
	for i := range all {
		all[i] = i
	}
	var out []*T
	for rows.Next() {
		item := new(T)
		if err := rows.Scan(r.mapping.destinations(reflect.ValueOf(item).Elem(), all)...); err != nil {
			return nil, fmt.Errorf("database: cannot read a row of %s: %w", r.table, err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("database: cannot read %s: %w", r.table, err)
	}
	return out, nil
}

// Find returns the entity with this primary key, or ErrNotFound.
// Symfony: find().
func (r *Repository[T]) Find(ctx context.Context, id any) (*T, error) {
	pk, err := r.primaryKey()
	if err != nil {
		return nil, err
	}
	return r.FindOneBy(ctx, Criteria{pk.name: id})
}

// FindOneBy returns the first entity matching the criteria, or ErrNotFound.
// Symfony: findOneBy().
func (r *Repository[T]) FindOneBy(ctx context.Context, criteria Criteria, opts ...FindOption) (*T, error) {
	found, err := r.FindBy(ctx, criteria, append(opts, Limit(1))...)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, ErrNotFound
	}
	return found[0], nil
}

// FindBy returns the entities matching the criteria. Symfony: findBy().
func (r *Repository[T]) FindBy(ctx context.Context, criteria Criteria, opts ...FindOption) ([]*T, error) {
	where, args, err := r.where(criteria)
	if err != nil {
		return nil, err
	}
	tail, err := r.tail(opts)
	if err != nil {
		return nil, err
	}
	return r.query(ctx, r.selectSQL()+where+tail, args...)
}

// FindAll returns every entity. Symfony: findAll().
func (r *Repository[T]) FindAll(ctx context.Context, opts ...FindOption) ([]*T, error) {
	return r.FindBy(ctx, nil, opts...)
}

// FindWhere returns the entities selected by a hand-written condition, for
// what Criteria cannot express. The clause follows WHERE and may end with
// ORDER BY and LIMIT; values go through ? placeholders, never into the
// text. Symfony: a custom repository method with a QueryBuilder.
//
//	r.FindWhere(ctx, "published = ? AND created_at > ? ORDER BY created_at DESC", true, since)
func (r *Repository[T]) FindWhere(ctx context.Context, clause string, args ...any) ([]*T, error) {
	return r.query(ctx, r.selectSQL()+" WHERE "+clause, args...)
}

// Count returns the number of entities matching the criteria.
// Symfony: count().
func (r *Repository[T]) Count(ctx context.Context, criteria Criteria) (int, error) {
	where, args, err := r.where(criteria)
	if err != nil {
		return 0, err
	}
	rows, err := r.db.Query(ctx, "SELECT COUNT(*) FROM "+r.db.dialect.quote(r.table)+where, args...)
	if err != nil {
		return 0, fmt.Errorf("database: cannot count %s: %w", r.table, err)
	}
	defer rows.Close()
	count := 0
	if rows.Next() {
		if err := rows.Scan(&count); err != nil {
			return 0, err
		}
	}
	return count, rows.Err()
}

func pointerTo[T any](r *Repository[T], item *T) (reflect.Value, error) {
	if item == nil {
		return reflect.Value{}, fmt.Errorf("database: cannot write a nil %s", r.mapping.typ)
	}
	return reflect.ValueOf(item).Elem(), nil
}

// Save inserts the entity when its generated primary key is still zero, and
// updates it otherwise. Symfony: persist() followed by flush().
//
// It needs a primary key generated by the database. With a key assigned by
// the application (a UUID), call Insert or Update explicitly.
func (r *Repository[T]) Save(ctx context.Context, item *T) error {
	v, err := pointerTo(r, item)
	if err != nil {
		return err
	}
	pk, err := r.primaryKey()
	if err != nil {
		return err
	}
	if !pk.auto {
		return fmt.Errorf("database: Save cannot tell a new %s from an existing one because its primary key is not generated; call Insert or Update", r.mapping.typ)
	}
	if v.FieldByIndex(pk.index).IsZero() {
		return r.Insert(ctx, item)
	}
	return r.Update(ctx, item)
}

// Insert adds the entity to the table. A generated primary key left at zero
// is filled with the value the database assigned.
func (r *Repository[T]) Insert(ctx context.Context, item *T) error {
	v, err := pointerTo(r, item)
	if err != nil {
		return err
	}
	d := r.db.dialect
	var names, marks []string
	var args []any
	generated := -1
	for i, c := range r.mapping.columns {
		if c.auto && v.FieldByIndex(c.index).IsZero() {
			if c.pk {
				generated = i
			}
			continue
		}
		names = append(names, d.quote(c.name))
		marks = append(marks, "?")
		args = append(args, r.mapping.value(v, i))
	}
	query := "INSERT INTO " + d.quote(r.table)
	switch {
	case len(names) > 0:
		query += " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	case d == MySQL:
		query += " () VALUES ()"
	default:
		query += " DEFAULT VALUES"
	}

	if generated >= 0 && d == Postgres {
		// PostgreSQL has no LastInsertId: ask for the key.
		rows, err := r.db.Query(ctx, query+" RETURNING "+d.quote(r.mapping.columns[generated].name), args...)
		if err != nil {
			return fmt.Errorf("database: cannot insert into %s: %w", r.table, err)
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return fmt.Errorf("database: cannot insert into %s: %w", r.table, err)
			}
			return fmt.Errorf("database: the insert into %s returned no key", r.table)
		}
		if err := rows.Scan(v.FieldByIndex(r.mapping.columns[generated].index).Addr().Interface()); err != nil {
			return fmt.Errorf("database: cannot read the key generated for %s: %w", r.table, err)
		}
		return rows.Err()
	}

	result, err := r.db.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("database: cannot insert into %s: %w", r.table, err)
	}
	if generated >= 0 {
		id, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("database: cannot read the key generated for %s: %w", r.table, err)
		}
		field := v.FieldByIndex(r.mapping.columns[generated].index)
		if field.CanInt() {
			field.SetInt(id)
		} else {
			field.SetUint(uint64(id))
		}
	}
	return nil
}

// Update writes every column of the entity to the row with its primary key.
// It returns ErrNotFound when that row does not exist.
func (r *Repository[T]) Update(ctx context.Context, item *T) error {
	v, err := pointerTo(r, item)
	if err != nil {
		return err
	}
	pk, err := r.primaryKey()
	if err != nil {
		return err
	}
	d := r.db.dialect
	var assignments []string
	var args []any
	for i, c := range r.mapping.columns {
		if c.pk {
			continue
		}
		assignments = append(assignments, d.quote(c.name)+" = ?")
		args = append(args, r.mapping.value(v, i))
	}
	if len(assignments) == 0 {
		return nil
	}
	args = append(args, r.mapping.value(v, r.mapping.pk))
	result, err := r.db.Exec(ctx, "UPDATE "+d.quote(r.table)+" SET "+strings.Join(assignments, ", ")+" WHERE "+d.quote(pk.name)+" = ?", args...)
	if err != nil {
		return fmt.Errorf("database: cannot update %s: %w", r.table, err)
	}
	return notFoundIfUntouched(result)
}

// Delete removes the row of the entity. It returns ErrNotFound when that
// row does not exist. Symfony: remove() followed by flush().
func (r *Repository[T]) Delete(ctx context.Context, item *T) error {
	v, err := pointerTo(r, item)
	if err != nil {
		return err
	}
	pk, err := r.primaryKey()
	if err != nil {
		return err
	}
	d := r.db.dialect
	result, err := r.db.Exec(ctx, "DELETE FROM "+d.quote(r.table)+" WHERE "+d.quote(pk.name)+" = ?", r.mapping.value(v, r.mapping.pk))
	if err != nil {
		return fmt.Errorf("database: cannot delete from %s: %w", r.table, err)
	}
	return notFoundIfUntouched(result)
}

func notFoundIfUntouched(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		// The driver cannot tell: do not invent a failure.
		return nil
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// Select runs a hand-written query and maps each row to a T by column
// name, for joins, aggregates and projections that are not an entity:
//
//	type AuthorStats struct {
//		Name  string
//		Posts int
//	}
//	stats, err := database.Select[AuthorStats](ctx, db,
//		"SELECT a.name, COUNT(p.id) AS posts FROM authors a LEFT JOIN posts p ON p.author_id = a.id GROUP BY a.name")
//
// A column of the result with no matching field is an error rather than
// silently dropped.
func Select[T any](ctx context.Context, db *DB, query string, args ...any) ([]*T, error) {
	mapping, err := mappingOf(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("database: cannot run the query: %w", err)
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	columns := make([]int, len(names))
	for i, name := range names {
		index, ok := mapping.byName[name]
		if !ok {
			index, ok = mapping.byName[strings.ToLower(name)]
		}
		if !ok {
			return nil, fmt.Errorf("database: the query returns a column %q that %s has no field for (columns: %s)", name, mapping.typ, strings.Join(mapping.columnNames(), ", "))
		}
		columns[i] = index
	}
	var out []*T
	for rows.Next() {
		item := new(T)
		if err := rows.Scan(mapping.destinations(reflect.ValueOf(item).Elem(), columns)...); err != nil {
			return nil, fmt.Errorf("database: cannot read a row: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
