package postgres_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/faustbrian/go-postgres/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func ExampleClassify() {
	// An INSERT that hits a unique constraint returns a *pgconn.PgError.
	err := fmt.Errorf("create user: %w", &pgconn.PgError{
		Code:           "23505",
		ConstraintName: "users_email_key",
		Detail:         "Key (email)=(ada@example.com) already exists.",
	})

	info := postgres.Classify(err)
	fmt.Println(info.Kind == postgres.ErrorUniqueViolation, info.SQLState, info.Constraint, info.Retryable)
	fmt.Println(postgres.IsUniqueViolation(err))
	// Output:
	// true 23505 users_email_key false
	// true
}

func ExampleRunTransaction() {
	// In an application, pass pool.Raw() as the Beginner.
	beginner := &exampleBeginner{}
	ctx := context.Background()

	err := postgres.RunTransaction(ctx, beginner, postgres.TransactionOptions{},
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE accounts SET balance = balance - $1 WHERE id = $2", 10, 1)
			return err
		})
	fmt.Println("first:", err, beginner.outcome)

	errInsufficient := errors.New("insufficient funds")
	err = postgres.RunTransaction(ctx, beginner, postgres.TransactionOptions{},
		func(context.Context, pgx.Tx) error { return errInsufficient })
	fmt.Println("second:", errors.Is(err, errInsufficient), beginner.outcome)
	// Output:
	// first: <nil> committed
	// second: true rolled back
}

// exampleBeginner stands in for a *pgxpool.Pool so the example runs without a
// database; it records how RunTransaction finished each transaction.
type exampleBeginner struct{ outcome string }

func (beginner *exampleBeginner) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return &exampleTx{beginner: beginner}, nil
}

type exampleTx struct {
	pgx.Tx
	beginner *exampleBeginner
}

func (tx *exampleTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (tx *exampleTx) Commit(context.Context) error {
	tx.beginner.outcome = "committed"
	return nil
}

func (tx *exampleTx) Rollback(context.Context) error {
	tx.beginner.outcome = "rolled back"
	return nil
}
