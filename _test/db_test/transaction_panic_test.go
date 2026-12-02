package db_test

// 回归：事务 panic 路径显式回滚（上游同步 2026-12-02 建议落地，对照 aifei
// 49ee7bf「Error 保传播 + 回滚」——事务只回滚，panic 原值上抛不改写）。

import (
	"context"
	"testing"

	"github.com/crazy-airhead/aifei-go/db"
)

func TestTransactionPanicRollback(t *testing.T) {
	setupTestDB(t)

	// fn panics mid-transaction: the tx must roll back (the insert must not
	// survive) and the panic value must propagate unchanged.
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic to propagate")
		}
		if r != "boom" {
			t.Fatalf("expected panic value \"boom\" unchanged, got %v", r)
		}
		count, err := db.Count("user")
		if err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("expected 0 rows after panic rollback, got %d", count)
		}
		// The rolled-back connection must be healthy for subsequent use.
		if err := db.Transaction(func(ctx context.Context) error {
			return nil
		}); err != nil {
			t.Fatalf("transaction unusable after panic rollback: %v", err)
		}
	}()

	_ = db.Transaction(func(ctx context.Context) error {
		db.WithCtx(ctx).InsertRow(db.NewRow("user").Set("name", "panic-rb").Set("age", 1))
		panic("boom")
	})
}

func TestTransactionOfPanicRollback(t *testing.T) {
	setupTestDB(t)

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic to propagate")
		}
		if r != "of-boom" {
			t.Fatalf("expected panic value \"of-boom\" unchanged, got %v", r)
		}
		count, err := db.Count("user")
		if err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("expected 0 rows after panic rollback, got %d", count)
		}
	}()

	_, _ = db.TransactionOf(func(ctx context.Context, tx *db.Tx) (string, error) {
		db.WithCtx(ctx).InsertRow(db.NewRow("user").Set("name", "panic-of").Set("age", 2))
		panic("of-boom")
	})
}

func TestTransactionNestedPanicRollsBackOuter(t *testing.T) {
	setupTestDB(t)

	// The inner call joins the outer tx (join is explicit: TransactionCtx must
	// receive the outer fn's ctx — a bare db.Transaction starts an INDEPENDENT
	// transaction, and two concurrent write txs hard-deadlock inside the
	// modernc shared-cache driver); the outer owner's defer must roll both
	// inserts back exactly once.
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic to propagate through both layers")
		}
		count, err := db.Count("user")
		if err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("expected outer rollback to discard both inserts, got %d rows", count)
		}
	}()

	_ = db.Transaction(func(ctx context.Context) error {
		db.WithCtx(ctx).InsertRow(db.NewRow("user").Set("name", "outer").Set("age", 1))
		return db.TransactionCtx(ctx, func(inner context.Context) error {
			db.WithCtx(inner).InsertRow(db.NewRow("user").Set("name", "inner").Set("age", 2))
			panic("inner-boom")
		})
	})
}
