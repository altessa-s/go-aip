// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package sqlbase_test

import (
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/backend/postgres"
	"github.com/altessa-s/go-aip/backend/sqlbase"
	"github.com/altessa-s/go-aip/backend/sqlbase/sqlbasetest"
	"github.com/altessa-s/go-aip/filter"
	"github.com/altessa-s/go-aip/listing"
	"github.com/altessa-s/go-aip/pagination/pagetoken"
	"github.com/altessa-s/go-aip/pagination/pagetoken/pagetokentest"
)

// canceledStatement is the error PostgreSQL reports for a statement stopped by its timeout (SQLSTATE 57014).
type canceledStatement struct{}

func (canceledStatement) Error() string    { return "canceling statement due to statement timeout" }
func (canceledStatement) SQLState() string { return "57014" }

// withoutProbe hides the optional Probe of the PostgreSQL dialect.
type withoutProbe struct{ sqlbase.ListDialect }

func scanSchema(t *testing.T) *listing.Schema {
	t.Helper()

	schema, err := listing.NewSchema([]listing.Field{
		{Name: "id", Kind: filter.FieldKindString}, {Name: "name", Kind: filter.FieldKindString}, {Name: "owner", Kind: filter.FieldKindString},
	}, []string{"name"}, nil)
	require.NoError(t, err)

	return schema
}

func scanDest(r *row) []any { return []any{&r.ID, &r.Name, &r.Owner} }

// scanRow is one row of a window: the identity, the sort key, the projection and the filter flag.
func scanRow(id, name string, matched bool) []driver.Value {
	return []driver.Value{id, name, id, name, "tenant-a", matched}
}

var scanColumns = []string{"id", "name", "id", "name", "owner", "matched"}

// scanScript answers the SELECT statements in order, with a nil reply meaning the statement timeout of PostgreSQL; the
// savepoint statements of a transaction succeed.
type scanScript struct {
	mu      sync.Mutex
	replies []*sqlbasetest.Reply
	queries []sqlbasetest.Call
}

func (s *scanScript) respond(query string, args []any) sqlbasetest.Reply {
	if !strings.HasPrefix(query, "SELECT") {
		return sqlbasetest.Reply{Affected: 1}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.queries = append(s.queries, sqlbasetest.Call{Query: query, Args: args})

	if len(s.replies) == 0 {
		return sqlbasetest.Reply{Err: canceledStatement{}}
	}

	r := s.replies[0]
	s.replies = s.replies[1:]

	if r == nil {
		return sqlbasetest.Reply{Err: canceledStatement{}}
	}

	return *r
}

func (s *scanScript) selects() []sqlbasetest.Call {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]sqlbasetest.Call(nil), s.queries...)
}

// plainReply answers a statement without the filter flag.
func plainReply(rows ...[]driver.Value) *sqlbasetest.Reply {
	return &sqlbasetest.Reply{Columns: scanColumns[:5], Rows: rows}
}

func rowsReply(rows ...[]driver.Value) *sqlbasetest.Reply {
	return &sqlbasetest.Reply{Columns: scanColumns, Rows: rows}
}

func scanEngine(t *testing.T, q sqlbase.Querier, codec pagetoken.Signer, opts ...sqlbase.ListEngineOption) *sqlbase.ListEngine[row] {
	t.Helper()

	opts = append([]sqlbase.ListEngineOption{
		sqlbase.WithListScopeKeys("owner"), sqlbase.WithListParentKey("owner"),
		sqlbase.WithListScanBudget(5 * time.Second), sqlbase.WithListScanWindow(3),
	}, opts...)

	l, err := sqlbase.NewListEngine(q, codec, scanSchema(t), "widgets", []string{"id", "name", "owner"}, scanDest, postgres.ListDialect{}, opts...)
	require.NoError(t, err)

	return l
}

func TestScanOptionsValidate(t *testing.T) {
	t.Parallel()

	db, _ := sqlbasetest.NewFakeDB(t, nil)
	schema := scanSchema(t)

	for _, tc := range []struct {
		name    string
		dialect sqlbase.ListDialect
		options []sqlbase.ListEngineOption
		ok      bool
	}{
		{"disabled by default", postgres.ListDialect{}, nil, true},
		{"budget", postgres.ListDialect{}, []sqlbase.ListEngineOption{sqlbase.WithListScanBudget(time.Second)}, true},
		{"budget and window", postgres.ListDialect{}, []sqlbase.ListEngineOption{sqlbase.WithListScanBudget(time.Second), sqlbase.WithListScanWindow(10)}, true},
		{"negative budget", postgres.ListDialect{}, []sqlbase.ListEngineOption{sqlbase.WithListScanBudget(-time.Second)}, false},
		{"zero window", postgres.ListDialect{}, []sqlbase.ListEngineOption{sqlbase.WithListScanWindow(0)}, false},
		{"negative window", postgres.ListDialect{}, []sqlbase.ListEngineOption{sqlbase.WithListScanWindow(-1)}, false},
		{"budget not below the time cap", postgres.ListDialect{},
			[]sqlbase.ListEngineOption{sqlbase.WithListScanBudget(time.Second), sqlbase.WithListMaxTime(time.Second)}, false},
		{"budget without a time cap", postgres.ListDialect{},
			[]sqlbase.ListEngineOption{sqlbase.WithListScanBudget(time.Hour), sqlbase.WithListMaxTime(0)}, true},
		{"dialect without probe", withoutProbe{postgres.ListDialect{}}, []sqlbase.ListEngineOption{sqlbase.WithListScanBudget(time.Second)}, false},
		{"dialect without probe and no budget", withoutProbe{postgres.ListDialect{}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := sqlbase.NewListEngine(db, nil, schema, "widgets", []string{"id", "name", "owner"}, scanDest, tc.dialect, tc.options...)
			if tc.ok {
				require.NoError(t, err)
				return
			}

			require.ErrorIs(t, err, listing.ErrInvalidSchema)
		})
	}

	require.Equal(t, 1000, sqlbase.DefaultScanWindow)
}

// TestScanFastPathUnchanged runs the page query once, as without a budget, when it finishes in time.
func TestScanFastPathUnchanged(t *testing.T) {
	t.Parallel()

	script := &scanScript{replies: []*sqlbasetest.Reply{plainReply(scanRow("1", "a", true)[:5], scanRow("2", "b", true)[:5], scanRow("3", "c", true)[:5])}}
	db, _ := sqlbasetest.NewFakeDB(t, script.respond)
	l := scanEngine(t, db, pagetokentest.Codec(t))

	got, err := l.List(t.Context(), "widgets.List", listing.Request{PageSize: 2, Parent: "tenant-a", OrderBy: "name"}, sqlbase.Scope{"owner": "tenant-a"})
	require.NoError(t, err)
	require.Len(t, got.Items, 2)
	require.NotEmpty(t, got.NextPageToken)

	calls := script.selects()
	require.Len(t, calls, 1)
	require.NotContains(t, calls[0].Query, "COALESCE")
	require.True(t, strings.HasSuffix(calls[0].Query, " LIMIT 3"), calls[0].Query)
}

// TestScanWindows follows the windows of a scan whose page query timed out: the filter moves to the select list, its argument
// stays $1 and the scope and cursor arguments follow it, and the scan resumes after the last row it examined.
func TestScanWindows(t *testing.T) {
	t.Parallel()

	script := &scanScript{replies: []*sqlbasetest.Reply{
		nil, // the page query
		rowsReply(scanRow("1", "a1", true), scanRow("2", "b2", false), scanRow("3", "a3", true)),
		rowsReply(scanRow("4", "a4", true)),
	}}
	db, _ := sqlbasetest.NewFakeDB(t, script.respond)
	l := scanEngine(t, db, pagetokentest.Codec(t))

	req := listing.Request{PageSize: 2, Parent: "tenant-a", OrderBy: "name", Filter: `name.startsWith("a")`}
	scope := sqlbase.Scope{"owner": "tenant-a"}

	got, err := l.List(t.Context(), "widgets.List", req, scope)
	require.NoError(t, err)
	require.Equal(t, []string{"1", "3"}, []string{got.Items[0].ID, got.Items[1].ID})
	require.NotEmpty(t, got.NextPageToken, "the third match proves more rows")

	calls := script.selects()
	require.Len(t, calls, 3)

	page, first, second := calls[0], calls[1], calls[2]
	require.Contains(t, page.Query, `WHERE (starts_with("name", ($1)::text)) AND ("owner" = $2)`)
	require.True(t, strings.HasSuffix(page.Query, " LIMIT 3"), page.Query)

	require.Contains(t, first.Query, `, COALESCE((`)
	require.Contains(t, first.Query, `), FALSE) FROM "widgets" AS "_listing" WHERE ("owner" = $2) ORDER BY "_listing"."name" ASC, "_listing"."id" ASC LIMIT 3`)
	require.Equal(t, []any{"a", "tenant-a"}, first.Args)

	require.Contains(t, second.Query, `WHERE ("owner" = $2) AND (`)
	require.Contains(t, second.Query, "$3")
	require.Contains(t, second.Query, "$4")
	require.NotContains(t, second.Query, "$5")
	require.Equal(t, []any{"a", "tenant-a", "a3", "3"}, second.Args, "the scan resumes after the last examined row")

	// The token follows the second item of the page, not the look-ahead match.
	req.PageToken = got.NextPageToken

	script.mu.Lock()
	script.replies = []*sqlbasetest.Reply{rowsReply()}
	script.mu.Unlock()

	_, err = l.List(t.Context(), "widgets.List", req, scope)
	require.NoError(t, err)

	calls = script.selects()
	require.Equal(t, []any{"a", "tenant-a", "a3", "3"}, calls[3].Args)
}

func TestScanWithoutFilterOmitsFlag(t *testing.T) {
	t.Parallel()

	script := &scanScript{replies: []*sqlbasetest.Reply{nil, plainReply(scanRow("1", "a", true)[:5])}}
	db, _ := sqlbasetest.NewFakeDB(t, script.respond)
	l := scanEngine(t, db, pagetokentest.Codec(t))

	got, err := l.List(t.Context(), "widgets.List", listing.Request{PageSize: 2, Parent: "tenant-a", OrderBy: "name"}, sqlbase.Scope{"owner": "tenant-a"})
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.Empty(t, got.NextPageToken, "a window shorter than its size ends the collection")

	calls := script.selects()
	require.Len(t, calls, 2)
	require.NotContains(t, calls[1].Query, "COALESCE")
	require.Equal(t, []any{"tenant-a"}, calls[1].Args)
}

// TestScanStoppedByTimeLimit returns the matches of the finished windows with a token after the last row they examined,
// and the timeout error when no row was examined.
func TestScanStoppedByTimeLimit(t *testing.T) {
	t.Parallel()

	req := listing.Request{PageSize: 2, Parent: "tenant-a", OrderBy: "name", Filter: `name.startsWith("a")`}
	scope := sqlbase.Scope{"owner": "tenant-a"}
	window := rowsReply(scanRow("1", "b1", false), scanRow("2", "a2", true), scanRow("3", "b3", false))

	t.Run("short page and token", func(t *testing.T) {
		t.Parallel()

		req := req
		script := &scanScript{replies: []*sqlbasetest.Reply{nil, window, nil}}
		db, _ := sqlbasetest.NewFakeDB(t, script.respond)
		l := scanEngine(t, db, pagetokentest.Codec(t))

		got, err := l.List(t.Context(), "widgets.List", req, scope)
		require.NoError(t, err)
		require.Len(t, got.Items, 1)
		require.Equal(t, "2", got.Items[0].ID)
		require.NotEmpty(t, got.NextPageToken)

		req.PageToken = got.NextPageToken

		script.mu.Lock()
		script.replies = []*sqlbasetest.Reply{rowsReply()}
		script.mu.Unlock()

		_, err = l.List(t.Context(), "widgets.List", req, scope)
		require.NoError(t, err)
		require.Equal(t, []any{"a", "tenant-a", "b3", "3"}, script.selects()[3].Args, "the token follows the last examined row, which did not match")
	})

	t.Run("nothing examined", func(t *testing.T) {
		t.Parallel()

		script := &scanScript{}
		db, _ := sqlbasetest.NewFakeDB(t, script.respond)
		l := scanEngine(t, db, pagetokentest.Codec(t))

		_, err := l.List(t.Context(), "widgets.List", req, scope)
		require.ErrorIs(t, err, sqlbase.ErrTimeout)
	})

	t.Run("no codec", func(t *testing.T) {
		t.Parallel()

		script := &scanScript{replies: []*sqlbasetest.Reply{nil, window, nil}}
		db, _ := sqlbasetest.NewFakeDB(t, script.respond)
		l := scanEngine(t, db, nil)

		_, err := l.List(t.Context(), "widgets.List", req, scope)
		require.ErrorIs(t, err, sqlbase.ErrTimeout)
	})
}

// TestScanInTransaction wraps every statement in its own savepoint and leaves the transaction open.
func TestScanInTransaction(t *testing.T) {
	t.Parallel()

	script := &scanScript{replies: []*sqlbasetest.Reply{nil, plainReply(scanRow("1", "a", true)[:5])}}
	db, fake := sqlbasetest.NewFakeDB(t, script.respond)

	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	l := scanEngine(t, tx, pagetokentest.Codec(t), sqlbase.WithListScanBudget(time.Minute), sqlbase.WithListMaxTime(2*time.Minute))

	got, err := l.List(t.Context(), "widgets.List", listing.Request{PageSize: 2, Parent: "tenant-a", OrderBy: "name"}, sqlbase.Scope{"owner": "tenant-a"})
	require.NoError(t, err)
	require.Len(t, got.Items, 1)

	var kinds []string

	for _, c := range fake.Calls() {
		require.True(t, c.InTx)

		kinds = append(kinds, strings.SplitN(c.Query, " ", 2)[0]+" "+strings.SplitN(c.Query, " ", 3)[1])
	}

	require.Equal(t, []string{
		"SAVEPOINT aip_count_probe", "SET LOCAL", "SELECT \"id\"::text,", "ROLLBACK TO", "RELEASE SAVEPOINT",
		"SAVEPOINT aip_count_probe", "SET LOCAL", "SELECT \"id\"::text,", "ROLLBACK TO", "RELEASE SAVEPOINT",
	}, kinds)
	require.Zero(t, fake.Rollbacks())
}
