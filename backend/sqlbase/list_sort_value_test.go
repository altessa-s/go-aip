// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package sqlbase

import (
	"math"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/altessa-s/go-aip/filter"
	"github.com/altessa-s/go-aip/pagination/pagetoken"
)

func TestDecodeSortValueRoundTripsSpecialValues(t *testing.T) {
	t.Parallel()

	for _, value := range []struct {
		name string
		in   any
		kind filter.FieldKind
		want any
	}{
		{name: "positive infinity", in: math.Inf(1), kind: filter.FieldKindFloat, want: math.Inf(1)},
		{name: "negative infinity", in: math.Inf(-1), kind: filter.FieldKindFloat, want: math.Inf(-1)},
		{name: "non UTF-8 string", in: string([]byte{0xff, 0xfe}), kind: filter.FieldKindString, want: string([]byte{0xff, 0xfe})},
	} {
		t.Run(value.name, func(t *testing.T) {
			t.Parallel()

			sortValue, err := pagetoken.NewSortValue(value.in)
			require.NoError(t, err)
			got, err := decodeSortValue(sortValue, DefaultSQLKind(value.kind))
			require.NoError(t, err)
			require.Equal(t, value.want, got)
		})
	}
}

func TestSortValueExposesDecimalWithoutFormatting(t *testing.T) {
	t.Parallel()

	want := decimal.RequireFromString("1e6111")
	sortValue, err := pagetoken.NewSortValue(want)
	require.NoError(t, err)
	got, err := decodeSortValue(sortValue, DefaultSQLKind(filter.FieldKindDecimal))
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestNumericScopeAndScannedExponentBounds(t *testing.T) {
	t.Parallel()

	got, err := normalizeScope("1e10000", Numeric, 0)
	require.NoError(t, err)
	require.Equal(t, decimal.New(1, 10000).String(), got)

	for _, bad := range []string{"1e10001", "1e-10001", "0e-999999999"} {
		_, err = normalizeScope(bad, Numeric, 0)
		require.ErrorContains(t, err, "exponent is out of range", bad)
	}

	engine := &ListEngine[struct{}]{opts: &listOptions{
		positionCodec:      pagetoken.ScalarPositionCodec{},
		timestampPrecision: time.Millisecond,
	}}
	keys := []ListOrderKey{{StorageKind: Numeric}}

	for _, bad := range []string{"1e10001", "1e-10001", "0e-999999999"} {
		v := any(bad)
		_, err = engine.scannedSortValue([]any{&v, &v}, keys, 1)
		require.ErrorContains(t, err, "exponent is out of range", bad)

		_, err = scannedIdentity(&v, Numeric)
		require.ErrorContains(t, err, "exponent is out of range", bad)
	}

	okText := any("1e10000")
	sv, err := engine.scannedSortValue([]any{&okText, &okText}, keys, 1)
	require.NoError(t, err)

	val, hasVal := sv.Value()
	require.True(t, hasVal)
	require.True(t, decimal.New(1, 10000).Equal(val.(decimal.Decimal)))

	id, err := scannedIdentity(&okText, Numeric)
	require.NoError(t, err)
	require.True(t, decimal.New(1, 10000).Equal(id.(decimal.Decimal)))
}
