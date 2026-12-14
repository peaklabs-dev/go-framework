package model

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"go.laravel.com/db"
)

// Attach links persisted models to m through the only join-table relationship
// that holds their type. It accepts model values or pointers:
//
//	err := model.Attach(ctx, &post, tag)
//	err := model.Attach(ctx, &post, tags...)
//
// Passing a key that is already attached inserts a duplicate row (or fails on
// a unique index). Use [AttachMissing] to add only missing keys or
// [Sync] to replace the full list. If the relationship's join-row struct declares
// CreatedAt or UpdatedAt fields, Attach sets them automatically.
//
// Attach returns an error for a model with a zero ID. It panics if it can't
// infer one relationship. Use [AttachTo] to name it or pass primary keys.
func Attach[T, R any](ctx context.Context, m *T, related ...R) error {
	return attach(ctx, m, "Attach", related)
}

// AttachTo links primary keys or persisted models to m through the named
// belongs_to_many, morph_to_many, or morphed_by_many relationship:
//
//	err := model.AttachTo(ctx, &post, "tags", tag.ID)
func AttachTo[T, K any](ctx context.Context, m *T, relation string, keys ...K) error {
	return attach(ctx, m, "AttachTo", keys, relation)
}

func attach[T, K any](ctx context.Context, m *T, operation string, keys []K, name ...string) error {
	join, err := joinOf[K](m, operation, name...)
	if err != nil {
		return err
	}
	resolved, err := join.resolveKeys(keys, operation)
	if err != nil {
		return err
	}

	return join.insert(ctx, resolved, nil)
}

// AttachWith inserts join rows like [Attach] and sets extra columns on each
// row. Pass the relationship name last for IDs or when several relationships
// hold the same model. Use pointers for models that aren't comparable.
//
//	err := model.AttachWith(ctx, &user, map[*Role]db.Values{
//		&admin: {"level": "owner", "expires_at": expires},
//	})
func AttachWith[T any, K comparable](ctx context.Context, m *T, links map[K]db.Values, name ...string) error {
	j, err := joinOf[K](m, "AttachWith", name...)
	if err != nil {
		return err
	}

	ids, models, err := j.indexInputs(slices.Collect(maps.Keys(links)), "AttachWith", true)
	if err != nil {
		return err
	}
	sortKeys(ids)
	return j.insert(ctx, ids, func(id any) db.Values { return resolveValues(links[models[keyString(id)]]) })
}

// UpdateJoinRow updates extra columns on the join table row linking m to key
// (a persisted model or primary key). Pass the relationship name last for a
// primary key or when several relationships hold the same model:
//
//	err := model.UpdateJoinRow(ctx, &user, admin, db.Values{"level": "member"})
//
// If the join-row struct declares an UpdatedAt field and values does not set
// updated_at, UpdateJoinRow updates it automatically. If m is not linked to
// key, UpdateJoinRow makes no changes and returns nil.
func UpdateJoinRow[T, K any](ctx context.Context, m *T, key K, values db.Values, name ...string) error {
	join, err := joinOf[K](m, "UpdateJoinRow", name...)
	if err != nil {
		return err
	}
	values = resolveValues(values)
	if len(values) == 0 {
		return nil
	}
	resolved, err := join.resolveKey(key, "UpdateJoinRow")
	if err != nil {
		return err
	}

	return join.update(ctx, resolved, values)
}

// Detach removes the links to persisted models and returns the number of
// deleted join rows. It infers the relationship like [Attach]. With no
// models it deletes nothing; to remove every link, call [DetachAll].
func Detach[T, R any](ctx context.Context, m *T, related ...R) (int64, error) {
	return detach(ctx, m, "Detach", related)
}

// DetachFrom removes the links to primary keys or persisted models through
// the named relationship and returns the number of deleted join rows.
func DetachFrom[T, K any](ctx context.Context, m *T, relation string, keys ...K) (int64, error) {
	return detach(ctx, m, "DetachFrom", keys, relation)
}

// DetachAll removes every link from m to models of type R and returns the
// number of deleted join rows. The related models stay. Pass the relationship
// name last when several relationships hold R:
//
//	removed, err := model.DetachAll[Tag](ctx, &post)
//	removed, err := model.DetachAll[Role](ctx, &user, "admin_roles")
//
// Through a relationship with a scope, DetachAll removes only the links to
// the models the scope keeps.
func DetachAll[R, T any](ctx context.Context, m *T, name ...string) (int64, error) {
	if len(name) == 1 {
		s, related := schemaOf[T](), schemaOf[R]()
		if r := s.relation(name[0]); r.kind.joined() && schemaFor(r.related).model != related.model {
			panic(fmt.Sprintf("model: %s's %s are %s models, but DetachAll was given %s", s.name, r.name, r.related, related.typ))
		}
	}
	join, err := joinOf[R](m, "DetachAll", name...)
	if err != nil {
		return 0, err
	}
	rows, err := join.held(ctx)
	if err != nil {
		return 0, err
	}

	return rows.Delete(ctx)
}

func detach[T, K any](ctx context.Context, m *T, operation string, keys []K, name ...string) (int64, error) {
	join, err := joinOf[K](m, operation, name...)
	if err != nil || len(keys) == 0 {
		return 0, err
	}
	resolved, err := join.resolveKeys(keys, operation)
	if err != nil {
		return 0, err
	}

	rows, err := join.held(ctx)
	if err != nil {
		return 0, err
	}

	return rows.WhereIn(join.relatedColumn, resolved).Delete(ctx)
}

// Changes reports the keys or models attached, detached, or updated.
type Changes[K any] struct {
	// Attached holds the inputs that gained a join row.
	Attached []K `json:"attached"`
	// Detached holds the keys whose existing join rows were deleted.
	Detached []K `json:"detached"`
	// Updated holds the inputs whose existing join rows had columns updated.
	Updated []K `json:"updated"`
}

// Sync reconciles m's join-table relationship inside a transaction so it links
// to exactly keys, attaching missing keys and detaching any others:
//
//	changes, err := model.Sync(ctx, &post, "tags", form.TagIDs)
//
// An empty slice detaches every linked record, as [DetachAll] does. Use
// [SyncWith] to set extra join table columns on attached and kept rows.
func Sync[T, K any](ctx context.Context, m *T, relation string, keys []K) (Changes[K], error) {
	return relink(ctx, m, relation, "Sync", syncing(keys, nil, true), nil)
}

// SyncWith reconciles m's join-table relationship like [Sync] while writing
// the extra join table columns in links on both newly attached rows and
// existing rows that remain linked:
//
//	changes, err := model.SyncWith(ctx, &user, "roles", map[int64]db.Values{
//		owner.ID:  {"level": "owner"},
//		member.ID: {"level": "member"},
//	})
func SyncWith[T any, K comparable](ctx context.Context, m *T, relation string, links map[K]db.Values) (Changes[K], error) {
	values := func(key K) db.Values { return resolveValues(links[key]) }

	return relink(ctx, m, relation, "SyncWith", syncing(sortedKeys(links), values, true), values)
}

// AttachMissing infers the relationship like [Attach] and inserts only
// missing links. Attached holds the models it added.
//
//	changes, err := model.AttachMissing(ctx, &post, tutorial, release)
func AttachMissing[T, R any](ctx context.Context, m *T, related ...R) (Changes[R], error) {
	return attachMissing(ctx, m, "AttachMissing", related, nil)
}

// AttachMissingTo attaches only missing keys or persisted models through
// the named relationship. Attached holds the keys or models it added.
func AttachMissingTo[T, K any](ctx context.Context, m *T, relation string, keys ...K) (Changes[K], error) {
	return attachMissing(ctx, m, "AttachMissingTo", keys, nil, relation)
}

// AttachMissingWith attaches missing links and writes the supplied columns
// on both new and existing join rows. Links omitted from the map stay intact.
// Pass the relationship name last for IDs or ambiguous models, as in [AttachWith].
// Two entries for the same model ID return an error.
//
//	changes, err := model.AttachMissingWith(ctx, &user, map[*Role]db.Values{
//		&editor: {"level": "member"},
//	})
func AttachMissingWith[T any, K comparable](ctx context.Context, m *T, links map[K]db.Values, name ...string) (Changes[K], error) {
	return attachMissing(ctx, m, "AttachMissingWith", slices.Collect(maps.Keys(links)), func(key K) db.Values {
		return resolveValues(links[key])
	}, name...)
}

func attachMissing[T, K any](ctx context.Context, m *T, operation string, keys []K, values func(K) db.Values, name ...string) (Changes[K], error) {
	j, err := joinOf[K](m, operation, name...)
	if err != nil || len(keys) == 0 {
		return noChanges[K](), err
	}

	t := reflect.TypeFor[K]()
	if t.Kind() != reflect.Interface && t != j.related.model && t != reflect.PointerTo(j.related.model) {
		if values != nil {
			sortKeys(keys)
		}
		return j.relink(ctx, syncing(keys, values, false), values)
	}

	// Match by primary key, but report the caller's original models.
	ids, models, err := j.indexInputs(keys, operation, values != nil)
	if err != nil {
		return noChanges[K](), err
	}

	var columns func(any) db.Values
	if values != nil {
		sortKeys(ids)
		columns = func(id any) db.Values { return values(models[keyString(id)]) }
	}

	changed, err := j.relink(ctx, syncing(ids, columns, false), columns)
	result := noChanges[K]()
	for _, id := range changed.Attached {
		result.Attached = append(result.Attached, models[keyString(id)])
	}
	for _, id := range changed.Updated {
		result.Updated = append(result.Updated, models[keyString(id)])
	}

	return result, err
}

func syncing[K any](keys []K, values func(K) db.Values, detachMissing bool) func(linked []K) Changes[K] {
	return func(linked []K) Changes[K] {
		changes := noChanges[K]()
		if detachMissing {
			wanted := keySet(keys)
			for _, key := range linked {
				if !wanted[keyString(key)] {
					changes.Detached = append(changes.Detached, key)
				}
			}
		}

		isLinked := keySet(linked)
		for _, key := range distinct(keys) {
			switch {
			case !isLinked[keyString(key)]:
				changes.Attached = append(changes.Attached, key)
			case values != nil && len(values(key)) > 0:
				changes.Updated = append(changes.Updated, key)
			}
		}

		return changes
	}
}

// Toggle flips the attachment state of each key in keys inside a transaction:
// currently attached keys are detached, and unattached keys are attached:
//
//	changes, err := model.Toggle(ctx, &post, "tags", []int64{tag.ID})
func Toggle[T, K any](ctx context.Context, m *T, relation string, keys []K) (Changes[K], error) {
	return relink(ctx, m, relation, "Toggle", func(linked []K) Changes[K] {
		changes := noChanges[K]()
		isLinked := keySet(linked)
		for _, key := range distinct(keys) {
			if isLinked[keyString(key)] {
				changes.Detached = append(changes.Detached, key)
			} else {
				changes.Attached = append(changes.Attached, key)
			}
		}

		return changes
	}, nil)
}

func noChanges[K any]() Changes[K] {
	return Changes[K]{Attached: []K{}, Detached: []K{}, Updated: []K{}}
}

func keySet[K any](keys []K) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, key := range keys {
		set[keyString(key)] = true
	}

	return set
}

func distinct[K any](keys []K) []K {
	seen := map[string]bool{}

	return slices.DeleteFunc(slices.Clone(keys), func(key K) bool {
		ks := keyString(key)
		repeated := seen[ks]
		seen[ks] = true
		return repeated
	})
}

// relink reads the keys the model links to, and attaches, detaches, and
// updates the keys that change returns for them, in a transaction. The
// rows it inserts and updates get each key's values.
func relink[T, K any](ctx context.Context, m *T, relation, operation string, change func(linked []K) Changes[K], values func(K) db.Values) (Changes[K], error) {
	join, err := joinOf[K](m, operation, relation)
	if err != nil {
		return noChanges[K](), err
	}

	return join.relink(ctx, change, values)
}

func (j join) relink[K any](ctx context.Context, change func(linked []K) Changes[K], values func(K) db.Values) (Changes[K], error) {
	var changes Changes[K]
	err := db.Transaction(ctx, func(ctx context.Context) error {
		rows, err := j.held(ctx)
		if err != nil {
			return err
		}
		linked, err := rows.OrderBy(j.relatedColumn).Pluck[K](ctx, j.relatedColumn)
		if err != nil {
			return err
		}
		changes = change(linked)

		if len(changes.Detached) > 0 {
			if _, err := rows.WhereIn(j.relatedColumn, changes.Detached).Delete(ctx); err != nil {
				return err
			}
		}
		if err := j.insert(ctx, changes.Attached, values); err != nil {
			return err
		}
		for _, key := range changes.Updated {
			if err := j.update(ctx, key, values(key)); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return noChanges[K](), err
	}

	return changes, nil
}

// A join is the join table of one model's belongs_to_many, morph_to_many,
// or morphed_by_many relationship.
type join struct {
	table, parentColumn, relatedColumn string
	// key is the model's key, which its join rows hold.
	key any
	// morphColumn is a polymorphic join table's type column, and morph the
	// morph name its rows hold, or empty.
	morphColumn, morph string
	// createdAt and updatedAt are the timestamp columns that the
	// relationship's join row declares, or empty.
	createdAt, updatedAt string
	// scoped is a query of the related models of a relationship with a
	// scope, whose join rows its writes may change, or nil.
	scoped *db.Query
	// relatedKey is the related table's key column.
	relatedKey string
	// related is the related model's schema, used to extract keys when callers
	// pass model structs or pointers directly.
	related *schema
}

// joinFor returns the join table of r, a belongs_to_many relationship of
// the parent model whose key is given. When r's element type holds a join
// row with CreatedAt or UpdatedAt fields, its writes set those columns.
func (r *relation) joinFor(parent, related *schema, key any) join {
	j := join{table: r.joinTable(parent, related), parentColumn: r.parentColumnFor(parent), relatedColumn: r.relatedColumnFor(related), key: key, related: related}
	j.morphColumn, j.morph = r.joinMorph(parent, related)
	if related.join == nil {
		return j
	}
	for _, f := range related.join.fields {
		if f.typ != timeType && f.typ != reflect.PointerTo(timeType) {
			continue
		}
		switch f.Column {
		case "created_at":
			j.createdAt = f.Column
		case "updated_at":
			j.updatedAt = f.Column
		}
	}

	return j
}

// resolveKey extracts the primary key if key is a value or pointer of the
// join's related model type, returning key unchanged otherwise.
func (j join) resolveKey(key any, operation string) (any, error) {
	if key == nil {
		return key, nil
	}
	v := reflect.ValueOf(key)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			if v.Type().Elem() == j.related.model {
				return nil, fmt.Errorf("model: %s needs a persisted %s, got nil", operation, j.related.name)
			}
			return key, nil
		}
		v = v.Elem()
	}
	if v.Type() != j.related.model {
		return key, nil
	}
	ms := schemaFor(j.related.model)
	if err := ms.requireID(v, operation); err != nil {
		return nil, err
	}

	return ms.keyOf(v), nil
}

func (j join) indexInputs[K any](keys []K, operation string, withValues bool) ([]any, map[string]K, error) {
	ids := make([]any, 0, len(keys))
	inputs := make(map[string]K, len(keys))
	for _, key := range keys {
		id, err := j.resolveKey(key, operation)
		if err != nil {
			return nil, nil, err
		}
		k := keyString(id)
		if _, exists := inputs[k]; exists {
			if withValues {
				return nil, nil, fmt.Errorf("model: %s received multiple join rows for %s ID %s", operation, j.related.name, k)
			}
			continue
		}
		inputs[k] = key
		ids = append(ids, id)
	}
	return ids, inputs, nil
}

func (j join) resolveKeys[K any](keys []K, operation string) ([]any, error) {
	resolved := make([]any, len(keys))
	for i, key := range keys {
		k, err := j.resolveKey(key, operation)
		if err != nil {
			return nil, err
		}
		resolved[i] = k
	}

	return resolved, nil
}

// insert inserts a join row for each key, with the key's values when
// values isn't nil. Rows with the same columns share one statement.
func (j join) insert[K any](ctx context.Context, keys []K, values func(K) db.Values) error {
	var rows []db.Values
	at := stampTime(ctx)
	for _, key := range keys {
		row := db.Values{}
		if values != nil {
			maps.Copy(row, values(key))
		}
		row[j.parentColumn], row[j.relatedColumn] = j.key, key
		if j.morphColumn != "" {
			row[j.morphColumn] = j.morph
		}
		for _, column := range []string{j.createdAt, j.updatedAt} {
			if _, set := row[column]; column != "" && !set {
				row[column] = at
			}
		}
		if len(rows) > 0 && !sameColumns(rows[0], row) {
			if err := db.Table(j.table).Insert(ctx, rows...); err != nil {
				return err
			}
			rows = nil
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}

	return db.Table(j.table).Insert(ctx, rows...)
}

// update sets values on the join row of key, and its updated_at unless
// values sets it.
func (j join) update(ctx context.Context, key any, values db.Values) error {
	if _, set := values[j.updatedAt]; j.updatedAt != "" && !set {
		values = maps.Clone(values)
		values[j.updatedAt] = stampTime(ctx)
	}
	rows, err := j.held(ctx)
	if err != nil {
		return err
	}
	_, err = rows.Where(j.relatedColumn, "=", key).Update(ctx, values)

	return err
}

// held starts a query of the join rows that the model's relationship
// holds: every join row of the model, or with a scope, the rows of the
// related models it keeps. MySQL can't write a table that a subquery of
// the write reads, so it reads their keys first, from the writer so a
// lagging replica can't leave out or include the wrong rows.
func (j join) held(ctx context.Context) (*db.Query, error) {
	if j.scoped == nil {
		return j.rows(), nil
	}
	keys, err := j.scoped.Pluck[any](db.Writer(ctx), j.relatedKey)
	if err != nil {
		return nil, err
	}

	return j.rows().WhereIn(j.relatedColumn, keys), nil
}

func (j join) rows() *db.Query {
	q := db.Table(j.table).Where(j.parentColumn, "=", j.key)
	if j.morphColumn != "" {
		q = q.Where(j.morphColumn, "=", j.morph)
	}

	return q
}

func sameColumns(a, b db.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for column := range a {
		if _, ok := b[column]; !ok {
			return false
		}
	}

	return true
}

// sortedKeys returns the map's keys in order: numbers by value, and other
// keys by their text, so the rows and Changes come out the same each time.
func sortedKeys[K comparable](links map[K]db.Values) []K {
	keys := slices.Collect(maps.Keys(links))
	sortKeys(keys)
	return keys
}

func sortKeys[K any](keys []K) {
	slices.SortFunc(keys, func(a, b K) int {
		va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
		switch {
		case va.CanInt() && vb.CanInt():
			return cmp.Compare(va.Int(), vb.Int())
		case va.CanUint() && vb.CanUint():
			return cmp.Compare(va.Uint(), vb.Uint())
		}

		return cmp.Compare(keyString(a), keyString(b))
	})
}

// joinOf returns the join table of m's relationship. It panics when the
// relationship has no join table, and returns an error when m has no ID
// yet.
func joinOf[K, T any](m *T, operation string, name ...string) (join, error) {
	s := schemaOf[T]()
	// Point ambiguous calls to the method that accepts a name.
	named := operation
	switch operation {
	case "Attach", "AttachMissing":
		named += "To"
	case "Detach":
		named += "From"
	}
	r := s.joinRelation(reflect.TypeFor[K](), name, "model."+named)
	if !r.kind.joined() {
		panic(fmt.Sprintf("model: %s writes a join table, but %s's %s is a %s relationship, not belongs_to_many, morph_to_many, or morphed_by_many", operation, s.name, r.name, r.kind))
	}
	v := reflect.ValueOf(m).Elem()
	if err := s.requireID(v, operation); err != nil {
		return join{}, err
	}

	related := schemaFor(r.related)
	j := r.joinFor(s, related, s.keyOf(v))
	if r.scope != "" {
		j.scoped = r.rows(s, related, nil).Where(r.keys(s, related).remote, "=", j.key)
		j.relatedKey = related.table + "." + related.key.Column
	}

	return j, nil
}
