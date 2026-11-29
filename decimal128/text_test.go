// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package decimal128_test

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/altessa-s/go-aip/decimal128"
)

func TestParseText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		text        string
		coefficient int64
		exponent    int32
		outOfRange  bool
		malformed   bool
	}{
		{text: "1e10000", coefficient: 1, exponent: 10000},
		{text: "+1e10000", coefficient: 1, exponent: 10000},
		{text: "1.0e-9999", coefficient: 10, exponent: -10000},
		{text: "0e-10000", exponent: -10000},
		{text: "1e10001", outOfRange: true},
		{text: "1.0e-10000", outOfRange: true},
		{text: "0e10001", outOfRange: true},
		{text: "1e\u22122147483649", outOfRange: true},
		{text: "+1e+2147483648", outOfRange: true},
		{text: "bad.e2147483648", malformed: true},
		{text: "1e10001oops", malformed: true},
		{text: "exceeds MaxDecodeExponent (10000)", malformed: true},
		{text: ": fractional part too long", malformed: true},
		{text: "", malformed: true},
		{text: " 1 ", malformed: true},
		{text: " 1e2147483648", malformed: true},
		{text: "e2147483648", malformed: true},
		{text: ".e2147483648", malformed: true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()

			value, outOfRange, err := decimal128.ParseText(tc.text)
			if outOfRange != tc.outOfRange {
				t.Errorf("exponent out of range = %t, want %t", outOfRange, tc.outOfRange)
			}

			if tc.outOfRange || tc.malformed {
				_, parserErr := decimal.NewFromString(tc.text)
				if err == nil || parserErr == nil || err.Error() != parserErr.Error() {
					t.Errorf("error = %v, want the original parser error %v", err, parserErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got := value.Exponent(); got != tc.exponent {
				t.Errorf("exponent = %d, want %d", got, tc.exponent)
			}

			if got := value.CoefficientInt64(); got != tc.coefficient {
				t.Errorf("coefficient = %d, want %d", got, tc.coefficient)
			}
		})
	}
}
