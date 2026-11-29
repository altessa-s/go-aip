// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package pagetoken_test

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/pagination/pagetoken"
	"github.com/altessa-s/go-aip/pagination/pagetoken/pagetokentest"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// bytesCodec demonstrates extending both the scalar model and wire representation.
type bytesCodec struct{}

func (bytesCodec) Name() string { return "bytes-v1" }
func (bytesCodec) Normalize(v any, _ time.Duration) (pagetoken.SortValue, error) {
	b, ok := v.([]byte)
	if !ok {
		return pagetoken.SortValue{}, pagetoken.ErrUnsortableValue
	}

	return pagetoken.OpaqueSortValue(bytes.Clone(b)), nil
}

func (bytesCodec) Compare(a, b pagetoken.SortValue) int {
	av, _ := a.Value()
	bv, _ := b.Value()

	return bytes.Compare(av.([]byte), bv.([]byte))
}

func (bytesCodec) Marshal(v any) ([]byte, error) {
	p := v.(pagetoken.Position)
	id, _ := p.ID.Value()

	return json.Marshal(id)
}

func (c bytesCodec) Unmarshal(data []byte, v any) error {
	var b []byte
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}

	id, err := c.Normalize(b, time.Millisecond)
	if err != nil {
		return err
	}

	*v.(*pagetoken.Position) = pagetoken.Position{ID: id}

	return nil
}

func TestOpaquePositionCodec(t *testing.T) {
	t.Parallel()

	codec := bytesCodec{}
	first, err := codec.Normalize([]byte{1}, time.Millisecond)
	require.NoError(t, err)
	second, err := codec.Normalize([]byte{2}, time.Millisecond)
	require.NoError(t, err)
	tokens := pagetoken.NewTyped[pagetoken.Position](pagetokentest.Codec(t), pagetoken.WithPayloadCodec(codec))
	positions := []pagetoken.Position{{ID: first}, {ID: second}}
	pager := pagetoken.NewSlicePager(tokens, func(p pagetoken.Position) pagetoken.Position { return p }, pagetoken.ComparePositions(nil, false, codec))
	bindings := pagetoken.NewBindings("test", codec.Name())
	page, err := pager.Page(positions, 1, "", bindings)
	require.NoError(t, err)
	next, err := pager.Page(positions, 1, page.Next, bindings)
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	require.Zero(t, codec.Compare(second, next.Items[0].ID))

	_, err = json.Marshal(first)
	require.ErrorIs(t, err, pagetoken.ErrUnsortableValue)
}

func TestPositionTimestampResolutions(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC)

	for _, precision := range []time.Duration{time.Nanosecond, time.Microsecond, time.Millisecond, time.Second} {
		t.Run(precision.String(), func(t *testing.T) {
			t.Parallel()

			value, err := (pagetoken.ScalarPositionCodec{}).Normalize(&at, precision)
			require.NoError(t, err)

			raw, ok := value.Value()
			require.True(t, ok)
			require.Equal(t, at.Truncate(precision), raw)

			data, err := json.Marshal(value)
			require.NoError(t, err)

			var decoded pagetoken.SortValue
			require.NoError(t, json.Unmarshal(data, &decoded))
			require.Zero(t, value.Compare(decoded))
		})
	}
}

func TestPositionTimestampBeyondRFC3339(t *testing.T) {
	t.Parallel()

	at := time.Date(10000, 1, 1, 0, 0, 0, 123456789, time.UTC)
	value, err := (pagetoken.ScalarPositionCodec{}).Normalize(at, time.Nanosecond)
	require.NoError(t, err)
	data, err := json.Marshal(value)
	require.NoError(t, err)

	var decoded pagetoken.SortValue
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Zero(t, value.Compare(decoded))
}

func TestDecimalOrderingBeyondBSONRange(t *testing.T) {
	t.Parallel()

	// In-memory SortValue ordering remains bounded across the full int32 exponent range.
	huge := mustSortValue(t, decimal.New(1, math.MaxInt32))
	tiny := mustSortValue(t, decimal.New(1, math.MinInt32))
	require.Positive(t, huge.Compare(mustSortValue(t, math.MaxFloat64)))
	require.Negative(t, tiny.Compare(mustSortValue(t, math.SmallestNonzeroFloat64)))
	require.Positive(t, huge.Compare(tiny))

	// Values beyond BSON Decimal128 ([-6176, 6111]) up to ±MaxDecodeExponent remain wire-representable and round-trip.
	maxWire := mustSortValue(t, decimal.New(1, int32(decimal.MaxDecodeExponent)))
	minWire := mustSortValue(t, decimal.New(1, -int32(decimal.MaxDecodeExponent)))
	require.Positive(t, maxWire.Compare(mustSortValue(t, math.MaxFloat64)))
	require.Positive(t, maxWire.Compare(mustSortValue(t, decimal.New(1, 6144))))
	require.Negative(t, minWire.Compare(mustSortValue(t, math.SmallestNonzeroFloat64)))
	require.Negative(t, minWire.Compare(mustSortValue(t, decimal.New(1, -6176))))
	require.Positive(t, maxWire.Compare(minWire))

	for _, value := range []pagetoken.SortValue{maxWire, minWire} {
		data, err := json.Marshal(value)
		require.NoError(t, err)

		var decoded pagetoken.SortValue
		require.NoError(t, json.Unmarshal(data, &decoded))
		require.Zero(t, value.Compare(decoded))
	}
}

func TestPageTokenDecimalExponentBounds(t *testing.T) {
	t.Parallel()

	codec := pagetokentest.Codec(t)
	tokens := pagetoken.NewTyped[pagetoken.Position](codec)
	b := pagetoken.NewBindings("test.List", "price:1")

	for _, exp := range []int32{-10001, 10001} {
		pos := pagetoken.Position{
			Keys: []pagetoken.SortValue{mustSortValue(t, decimal.New(1, exp))},
			ID:   mustSortValue(t, "1"),
		}
		token, err := tokens.Issue(pos, b)
		require.ErrorIs(t, err, pagetoken.ErrUnsortableValue)
		require.Empty(t, token)
	}

	for _, tc := range []struct {
		name    string
		payload string
		want    decimal.Decimal
	}{
		{name: "max positive exponent", payload: `{"k":[{"d":"1e10000"}],"i":{"s":"1"}}`, want: decimal.New(1, 10000)},
		{name: "max negative exponent", payload: `{"k":[{"d":"1e-10000"}],"i":{"s":"1"}}`, want: decimal.New(1, -10000)},
		{name: "zero with max negative exponent", payload: `{"k":[{"d":"0e-10000"}],"i":{"s":"1"}}`, want: decimal.Zero},
	} {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Parallel()

			tok, err := codec.Issue([]byte(tc.payload), b)
			require.NoError(t, err)

			pos, first, err := tokens.Resolve(tok, b)
			require.NoError(t, err)
			require.False(t, first)
			require.Zero(t, pos.Keys[0].Compare(mustSortValue(t, tc.want)))
		})
	}

	for _, tc := range []struct {
		name    string
		payload string
	}{
		{name: "exponent above 10000", payload: `{"k":[{"d":"1e10001"}],"i":{"s":"1"}}`},
		{name: "exponent below -10000", payload: `{"k":[{"d":"1e-10001"}],"i":{"s":"1"}}`},
		{name: "max int32 exponent", payload: `{"k":[{"d":"1e2147483647"}],"i":{"s":"1"}}`},
		{name: "zero with out-of-range exponent", payload: `{"k":[{"d":"0e2147483647"}],"i":{"s":"1"}}`},
	} {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Parallel()

			tok, err := codec.Issue([]byte(tc.payload), b)
			require.NoError(t, err)

			_, _, err = tokens.Resolve(tok, b)
			require.ErrorIs(t, err, pagetoken.ErrInvalidToken)
			require.ErrorIs(t, err, pagetoken.ErrUnsortableValue)
			require.Equal(t, pagetoken.FailureMalformed, pagetoken.Classify(err))
			require.ErrorContains(t, err, "exponent is out of range")

			fieldErr := pagetoken.TokenFieldError(err)
			require.ErrorIs(t, fieldErr, coreerrs.ErrInvalidArgument)
			require.ErrorIs(t, fieldErr, pagetoken.ErrInvalidToken)
		})
	}
}
