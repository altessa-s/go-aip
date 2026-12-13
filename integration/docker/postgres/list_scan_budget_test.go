// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

//go:build integration_docker

package postgres_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/backend/postgres"
	"github.com/altessa-s/go-aip/backend/sqlbase"
	"github.com/altessa-s/go-aip/listing"
	"github.com/altessa-s/go-aip/pagination/pagetoken/pagetokentest"
)

// slowAssets reads assets through a volatile predicate that sleeps per row, so a statement costs time in proportion to the rows it
// examines.
func slowAssets(sleep string) sqlbase.ListEngineOption {
	return sqlbase.WithListTableExpression(`SELECT a.* FROM assets a, LATERAL (SELECT pg_sleep(` + sleep + `) WHERE a.id IS NOT NULL) s`)
}

func scanEngine(t *testing.T, q sqlbase.Querier, opts ...sqlbase.ListEngineOption) *sqlbase.ListEngine[string] {
	t.Helper()

	l, err := postgres.NewListEngine(q, pagetokentest.Codec(t), assetSchema(t, "createTime"), "assets", []string{"id"}, idDest,
		append(assetOptions(), opts...)...)
	require.NoError(t, err)

	return l
}

// walkScan reads every page of req and returns the ids in page order and the number of pages that held fewer than the page size
// while more followed. A call that examined no row reports a timeout and is repeated, as a client would.
func walkScan(t *testing.T, l *sqlbase.ListEngine[string], req listing.Request) (ids []string, short int) {
	t.Helper()

	for range 200 {
		p, err := l.List(t.Context(), "assets", req, nil)
		if errors.Is(err, sqlbase.ErrTimeout) {
			continue
		}

		require.NoError(t, err)

		ids = append(ids, p.Items...)
		if p.NextPageToken == "" {
			return ids, short
		}

		if len(p.Items) < int(req.PageSize) {
			short++
		}

		req.PageToken = p.NextPageToken
	}

	require.FailNow(t, "the walk did not end")

	return nil, 0
}

func TestScanBudgetFastQueryUnchanged(t *testing.T) {
	t.Parallel()

	db := assetStore(t)
	plain := scanEngine(t, db)
	budgeted := scanEngine(t, db, sqlbase.WithListScanBudget(5*time.Second))

	for _, req := range []listing.Request{
		{PageSize: 7, OrderBy: "id"},
		{PageSize: 3, OrderBy: "id desc", Filter: `kind == 1`},
		{PageSize: 6, OrderBy: "createTime", Filter: `kind != 2`},
	} {
		want := walk(t, plain, req)
		require.NotEmpty(t, want)
		require.Equal(t, want, walk(t, budgeted, req), req.OrderBy+" "+req.Filter)
	}
}

// TestScanBudgetSlowTable follows the tokens of a table too slow for one page query: pages are short, and the pages together are the
// filtered, ordered set without repeats.
func TestScanBudgetSlowTable(t *testing.T) {
	t.Parallel()

	db := assetStore(t)
	opts := []sqlbase.ListEngineOption{slowAssets("0.02"), sqlbase.WithListScanBudget(300 * time.Millisecond), sqlbase.WithListScanWindow(4)}

	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	for name, q := range map[string]sqlbase.Querier{"pool": db, "transaction": tx} {
		t.Run(name, func(t *testing.T) {
			l := scanEngine(t, q, opts...)

			for _, tc := range []struct {
				req  listing.Request
				want string
			}{
				{listing.Request{PageSize: 6, OrderBy: "id", Filter: `kind == 1`}, `SELECT id::text FROM assets WHERE kind = 1 ORDER BY id`},
				{listing.Request{PageSize: 6, OrderBy: "id desc", Filter: `kind == 1`}, `SELECT id::text FROM assets WHERE kind = 1 ORDER BY id DESC`},
				{listing.Request{PageSize: 12, OrderBy: "id"}, `SELECT id::text FROM assets ORDER BY id`},
			} {
				got, short := walkScan(t, l, tc.req)
				require.Equal(t, query(t, db, tc.want), got, tc.req.OrderBy+" "+tc.req.Filter)
				require.Positive(t, short, "a table of 40 rows at 20ms each cannot be read by one 150ms probe")
			}
		})
	}

	var timeout string
	require.NoError(t, tx.QueryRowContext(t.Context(), `SHOW statement_timeout`).Scan(&timeout))
	require.Equal(t, "0", timeout, "the savepoints restored the timeout and the transaction is usable")

	var one int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT 1`).Scan(&one))
}

// TestScanBudgetTooSmall reports the timeout, never the position of the request, when no row was examined.
func TestScanBudgetTooSmall(t *testing.T) {
	t.Parallel()

	db := assetStore(t)
	opts := []sqlbase.ListEngineOption{slowAssets("1"), sqlbase.WithListScanBudget(100 * time.Millisecond)}

	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	for name, q := range map[string]sqlbase.Querier{"pool": db, "transaction": tx} {
		t.Run(name, func(t *testing.T) {
			l := scanEngine(t, q, opts...)

			start := time.Now()
			_, err := l.List(t.Context(), "assets", listing.Request{PageSize: 5, OrderBy: "id", Filter: `kind == 1`}, nil)
			require.ErrorIs(t, err, sqlbase.ErrTimeout)
			require.Less(t, time.Since(start), 900*time.Millisecond)
		})
	}

	var one int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT 1`).Scan(&one), "the transaction is usable")
}

// TestScanBudgetCounts leaves Count and BoundedCount to the time cap and their own probe.
func TestScanBudgetCounts(t *testing.T) {
	t.Parallel()

	db := assetStore(t)
	l := scanEngine(t, db, sqlbase.WithListScanBudget(time.Second))

	n, err := l.Count(t.Context(), listing.Request{Filter: `kind == 1`}, nil)
	require.NoError(t, err)
	require.Equal(t, int64(8), n)

	got, err := l.BoundedCount(t.Context(), listing.Request{Filter: `kind == 1`}, nil)
	require.NoError(t, err)
	require.Equal(t, sqlbase.Total{Count: 8, Exact: true}, got)
}
