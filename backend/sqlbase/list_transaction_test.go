// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package sqlbase_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/backend/postgres"
	"github.com/altessa-s/go-aip/backend/sqlbase"
	"github.com/altessa-s/go-aip/backend/sqlbase/sqlbasetest"
	"github.com/altessa-s/go-aip/listing"
	"github.com/altessa-s/go-aip/pagination/pagetoken"
	"github.com/altessa-s/go-aip/pagination/pagetoken/pagetokentest"
)

type pausedProbeDialect struct {
	postgres.ListDialect
	resume <-chan struct{}
}

func (d pausedProbeDialect) ProbeCount(ctx context.Context, q sqlbase.Querier, query string, args []any, maxTime time.Duration) (int64, bool, error) {
	return d.ListDialect.ProbeCount(ctx, pausedProbeQuerier{Querier: q, resume: d.resume}, query, args, maxTime)
}

type pausedProbeQuerier struct {
	sqlbase.Querier
	resume <-chan struct{}
}

func (q pausedProbeQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := q.Querier.(interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}).ExecContext(ctx, query, args...)
	if err == nil && strings.HasPrefix(query, "SAVEPOINT ") {
		<-q.resume
	}

	return result, err
}

func TestListTransactionSerializesProbe(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := "one engine"
		if shared {
			name = "shared coordinator"
		}

		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				testListTransactionSerializesProbe(t, shared)
			})
		})
	}
}

func testListTransactionSerializesProbe(t *testing.T, shared bool) {
	t.Helper()

	db, fake := sqlbasetest.NewFakeDB(t, func(query string, _ []any) sqlbasetest.Reply {
		if strings.HasPrefix(query, "SELECT COUNT(*)") {
			return sqlbasetest.Reply{Columns: []string{"count"}, Rows: [][]driver.Value{{int64(1)}}}
		}

		return sqlbasetest.Reply{}
	})
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	resume := make(chan struct{})
	dest := func(id *string) []any { return []any{id} }
	dialect := pausedProbeDialect{resume: resume}

	var (
		coordinator *sqlbase.ListTransaction
		opts        []sqlbase.ListEngineOption
	)

	if shared {
		coordinator = sqlbase.NewListTransaction(tx)
		opts = append(opts, sqlbase.WithListTransaction(coordinator))
	}

	l := sqlbase.MustNewListEngine(tx, nil, countSchema(t), "items", []string{"id"}, dest, dialect, opts...)

	reader := l
	if shared {
		reader = postgres.MustNewListEngine(nil, nil, countSchema(t), "items", []string{"id"}, dest, opts...)
	}

	ctx := t.Context()
	req := listing.Request{}

	probeErr := make(chan error, 1)

	go func() {
		_, err := l.BoundedCount(ctx, req, nil, sqlbase.WithCountProbeTime(time.Second))
		probeErr <- err
	}()

	synctest.Wait()

	listErr := make(chan error, 1)

	go func() {
		_, err := reader.List(ctx, "items", req, nil)
		listErr <- err
	}()

	countErr := make(chan error, 1)

	go func() {
		_, err := reader.Count(ctx, req, nil)
		countErr <- err
	}()

	execErr := make(chan error, 1)

	if shared {
		go func() {
			execErr <- coordinator.Run(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, "UPDATE items SET name = 'changed'")
				return err
			})
		}()

		waitCtx, cancel := context.WithTimeout(ctx, time.Millisecond)
		err = coordinator.Run(waitCtx, func(*sql.Tx) error {
			t.Error("operation ran before probe cleanup")
			return nil
		})

		cancel()
	}

	synctest.Wait()

	duringProbe := fake.Calls()

	close(resume)
	require.NoError(t, <-probeErr)
	require.NoError(t, <-listErr)
	require.NoError(t, <-countErr)
	require.Equal(t, []sqlbasetest.Call{{Query: "SAVEPOINT aip_count_probe", Args: []any{}, InTx: true}}, duringProbe)

	wantCalls := 7

	if shared {
		require.NoError(t, <-execErr)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		wantCalls++
	}

	calls := fake.Calls()
	require.Len(t, calls, wantCalls)
	require.Equal(t, "ROLLBACK TO SAVEPOINT aip_count_probe", calls[3].Query)
	require.Equal(t, "RELEASE SAVEPOINT aip_count_probe", calls[4].Query)
}

type callbackSigner struct {
	pagetoken.Signer
	beforeIssue func() error
}

func (s callbackSigner) Issue(payload []byte, binds pagetoken.Bindings) (string, error) {
	if err := s.beforeIssue(); err != nil {
		return "", err
	}

	return s.Signer.Issue(payload, binds)
}

func TestListTransactionReleasesBeforeSigning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, fake := sqlbasetest.NewFakeDB(t, func(query string, _ []any) sqlbasetest.Reply {
			if strings.HasPrefix(query, "SELECT COUNT(*)") {
				return sqlbasetest.Reply{Columns: []string{"count"}, Rows: [][]driver.Value{{int64(2)}}}
			}

			return sqlbasetest.Reply{Columns: []string{"id", "name", "id"}, Rows: [][]driver.Value{{"a", "alpha", "a"}, {"b", "bravo", "b"}}}
		})
		tx, err := db.BeginTx(t.Context(), nil)
		require.NoError(t, err)

		defer func() { _ = tx.Rollback() }()

		var l *sqlbase.ListEngine[string]

		req := listing.Request{PageSize: 1}
		signer := callbackSigner{Signer: pagetokentest.Codec(t), beforeIssue: func() error {
			require.Equal(t, 1, fake.RowsClosed(), "list rows must be closed before signing")

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			_, err := l.Count(ctx, req, nil)

			return err
		}}
		l = postgres.MustNewListEngine(tx, signer, countSchema(t), "items", []string{"id"}, func(id *string) []any { return []any{id} })

		out, err := l.List(t.Context(), "items", req, nil)
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, out.Items)
		require.NotEmpty(t, out.NextPageToken)

		calls := fake.Calls()
		require.Len(t, calls, 2)
		require.True(t, calls[1].InTx, "the signer's count must run on the transaction")
	})
}

func TestListTransactionValidation(t *testing.T) {
	db, _ := sqlbasetest.NewFakeDB(t, nil)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	other, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	defer func() { _ = other.Rollback() }()

	coordinator := sqlbase.NewListTransaction(tx)
	schema := countSchema(t)
	dest := func(id *string) []any { return []any{id} }

	for _, tc := range []struct {
		name        string
		tx          *sql.Tx
		coordinator *sqlbase.ListTransaction
	}{
		{"nil transaction", tx, sqlbase.NewListTransaction(nil)},
		{"zero value", tx, &sqlbase.ListTransaction{}},
		{"mismatched transaction", other, coordinator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := postgres.NewListEngine(tc.tx, nil, schema, "items", []string{"id"}, dest, sqlbase.WithListTransaction(tc.coordinator))
			require.ErrorIs(t, err, listing.ErrInvalidSchema)
		})
	}

	callback := func(*sql.Tx) error {
		t.Error("invalid transaction ran the callback")
		return nil
	}

	for _, invalid := range []*sqlbase.ListTransaction{nil, sqlbase.NewListTransaction(nil), {}} {
		require.ErrorIs(t, invalid.Run(t.Context(), callback), listing.ErrInvalidSchema)
	}

	require.ErrorIs(t, coordinator.Run(t.Context(), nil), listing.ErrInvalidSchema)
}
