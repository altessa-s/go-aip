// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package sqlbase

import (
	"context"
	"time"

	"github.com/altessa-s/go-aip/pagination/pagetoken"
)

// fastPathDivisor splits the scan budget: the page query gets 1/fastPathDivisor of it.
const fastPathDivisor = 2

// queryBudgeted serves a page within the scan budget. The page query runs first under half the budget. When that is not enough,
// a keyset scan examines the collection in windows of rows for the rest of the budget: it keeps the rows that match the filter
// and, when the budget runs out, returns them with the position of the last row it examined, matched or not. pos is the position the
// request resumes after, if any.
func (l *ListEngine[T]) queryBudgeted(ctx, qctx context.Context, query string, args []any, p preparedList, pos *pagetoken.Position,
) ([]T, pagetoken.Position, bool, error) {
	start := time.Now()
	filtered := p.query.Filter != nil
	prober, _ := l.opts.dialect.(ListProbeDialect) // construction checked it

	var (
		items   []T
		last    pagetoken.Position
		hasMore bool
	)

	done, err := l.probe(ctx, qctx, prober, l.opts.scanBudget/fastPathDivisor, filtered, func(pctx context.Context) error {
		var e error

		items, last, hasMore, e = l.readPage(pctx, query, args, p)

		return e
	})
	if err != nil {
		return nil, pagetoken.Position{}, false, err
	}

	if done {
		return items, last, hasMore, nil
	}

	return l.scanWindows(ctx, qctx, prober, p, pos, start)
}

// probe runs fn under the dialect's time limit while holding the transaction coordinator, which covers the savepoint cleanup of the
// dialect. It classifies the error of fn.
func (l *ListEngine[T]) probe(ctx, qctx context.Context, prober ListProbeDialect, limit time.Duration, filtered bool,
	fn func(context.Context) error,
) (bool, error) {
	if err := l.tx.acquire(qctx); err != nil {
		return false, l.mapError(ctx, qctx, err, filtered)
	}

	defer l.tx.release()

	done, err := prober.Probe(qctx, l.q, limit, fn)
	if err != nil {
		return false, l.queryError(ctx, qctx, err, filtered)
	}

	return done, nil
}

// windowSQL renders the statement of one scan window: the page query with the filter moved into the SELECT list as its last
// column, so rows the filter rejects are still returned and their position known. Its filter arguments precede the arguments of
// the scope pins and the cursor, in placeholder number and in text order.
func (l *ListEngine[T]) windowSQL(p preparedList, pos *pagetoken.Position) (string, []any, error) {
	where, args, err := l.buildWhere("", p.args, p.pins, p.plan.keys, pos)
	if err != nil {
		return "", nil, err
	}

	sel := p.plan.selectList
	if p.filterSQL != "" {
		sel += ", COALESCE((" + p.filterSQL + "), FALSE)"
	}

	return l.opts.dialect.LimitSelect(sel+p.plan.fromSQL+where+p.plan.orderSQL, l.opts.scanWindow), args, nil
}

// scanState is what a scan collects across its windows.
type scanState[T any] struct {
	items []T
	// after is the position of the item that ends the page, once it has size items.
	after pagetoken.Position
	// examined reports whether a row was examined; last is the position of the last examined row.
	examined bool
	last     pagetoken.Position
}

// scanWindows is the keyset scan of [ListEngine.queryBudgeted].
func (l *ListEngine[T]) scanWindows(ctx, qctx context.Context, prober ListProbeDialect, p preparedList, pos *pagetoken.Position, start time.Time,
) ([]T, pagetoken.Position, bool, error) {
	var (
		size     = p.query.Size
		keys     = p.plan.keys
		filtered = p.query.Filter != nil
		st       = scanState[T]{items: make([]T, 0, size+1)}
	)

	for {
		remaining := l.opts.scanBudget - time.Since(start)
		if remaining <= 0 {
			break
		}

		query, args, err := l.windowSQL(p, pos)
		if err != nil {
			return nil, pagetoken.Position{}, false, err
		}

		var (
			scanned int
			tail    []any
		)

		done, err := l.probe(ctx, qctx, prober, remaining, filtered, func(pctx context.Context) error {
			var e error

			scanned, tail, e = l.readWindow(pctx, query, args, p, &st)

			return e
		})
		if err != nil {
			return nil, pagetoken.Position{}, false, err
		}

		if scanned > 0 {
			if st.last, err = l.position(tail[:len(keys)], keys); err != nil {
				return nil, pagetoken.Position{}, false, l.scanError(ctx, qctx, err, filtered)
			}

			st.examined = true
			pos = &st.last
		}

		if len(st.items) > size {
			return st.items[:size], st.after, true, nil
		}

		if done && scanned < l.opts.scanWindow {
			return st.items, pagetoken.Position{}, false, nil
		}

		if !done {
			break
		}
	}

	// The budget is spent. A page without a position to resume from cannot move the client forward.
	if !st.examined || l.codec == nil {
		return nil, pagetoken.Position{}, false, l.mapError(ctx, qctx, context.DeadlineExceeded, filtered)
	}

	return st.items, st.last, true, nil
}

// readWindow scans the rows of one window into st, stopping once the page has its look-ahead item. It returns the number of rows
// scanned, which a statement stopped by its time limit may have cut short, and the destinations of the last of them. Errors are
// unclassified, as those of [ListEngine.readPage].
func (l *ListEngine[T]) readWindow(qctx context.Context, query string, args []any, p preparedList, st *scanState[T]) (int, []any, error) {
	rows, err := l.q.QueryContext(qctx, query, args...)
	if err != nil {
		return 0, nil, err
	}

	defer func() { _ = rows.Close() }()

	var (
		keys      = p.plan.keys
		size      = p.query.Size
		n         = len(keys)
		filtering = p.filterSQL != ""
		sinks     = l.keySinks(keys, len(l.columns)+1)
		matched   = true
		scanned   int
		cur       T
	)

	for rows.Next() {
		var zero T

		cur = zero
		sinks = append(sinks[:n], l.dest(&cur)...)

		if filtering {
			sinks = append(sinks, &matched)
		}

		if err = rows.Scan(sinks...); err != nil {
			return scanned, sinks, scanFailure{err}
		}

		scanned++

		if !matched {
			if err = l.checkRow(sinks[:n], keys); err != nil {
				return scanned, sinks, scanFailure{err}
			}

			continue
		}

		st.items = append(st.items, cur)

		if len(st.items) == size && l.codec != nil {
			if st.after, err = l.position(sinks[:n], keys); err != nil {
				return scanned, sinks, scanFailure{err}
			}
		} else if err = l.checkRow(sinks[:n], keys); err != nil {
			return scanned, sinks, scanFailure{err}
		}

		if len(st.items) > size {
			return scanned, sinks, nil
		}
	}

	return scanned, sinks, rows.Err()
}
