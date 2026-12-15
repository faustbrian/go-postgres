# Reading rows into structs

[Documentation index](README.md) · [Repository entry](../README.md)

`postgres` does not add a query layer: read rows with pgx through `pool.Raw()`
or the `pgx.Tx` that `RunTransaction` passes to its callback. pgx maps result
columns onto struct fields by name.

```go
type User struct {
	ID        int64     `db:"id"`
	Email     string    `db:"email"`
	CreatedAt time.Time `db:"created_at"`
}

func listUsers(ctx context.Context, pool *postgres.Pool) ([]User, error) {
	rows, err := pool.Raw().Query(ctx,
		`SELECT id, email, created_at FROM users ORDER BY id LIMIT $1`, 100)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[User])
}
```

`pgx.CollectRows` reads every row, closes `rows` and returns the first scan or
query error. `pgx.RowToStructByName` matches each column to the field whose
`db` tag equals it; a field without a tag matches by name, ignoring case and
underscores, so `CreatedAt` also matches `created_at`. A `db:"-"` tag skips a
field. It fails when a column has no field or a field has no column. Use `pgx.RowToStructByNameLax` to allow fields
without a column, `pgx.RowToAddrOfStructByName` for `[]*User`, and
`pgx.RowTo[int64]` for a single column. Select explicit columns rather than
`*` so a schema change cannot break the mapping.

## One row, or no rows

```go
func findUser(ctx context.Context, pool *postgres.Pool, email string) (User, bool, error) {
	rows, err := pool.Raw().Query(ctx,
		`SELECT id, email, created_at FROM users WHERE email = $1`, email)
	if err != nil {
		return User{}, false, err
	}
	user, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[User])
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, err
	}
	return user, true, nil
}
```

`pgx.CollectOneRow` and `QueryRow(...).Scan` return `pgx.ErrNoRows` when the
query matched nothing. Treat that as an ordinary "not found" result, as above,
rather than a database failure; `postgres.Classify` reports it as
`ErrorUnknown` because it carries no SQLSTATE.

## Errors

Pass query errors to `postgres.Classify` or the `Is*` helpers to branch on
SQLSTATE categories such as unique violations, serialization failures or
timeouts. See [SQLSTATE and error classification](errors.md) and the
`ExampleClassify` example. Run multi-statement work inside
`postgres.RunTransaction`; see [transactions](transactions.md) and the
`ExampleRunTransaction` example.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
