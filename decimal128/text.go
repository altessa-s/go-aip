// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package decimal128

import (
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

// ParseText parses decimal text with [decimal.NewFromString] and returns its original error, if any.
// exponentOutOfRange reports whether parsing failed because the exponent (the written exponent minus
// the fractional digit count) was out of range. The default inclusive range is [-10000, 10000]
// ([decimal.MaxDecodeExponent]), even for zero coefficients. The returned decimal retains trailing zeros.
// ParseText does not check decimal128 representability, which callers can check with [Fits] or [Canonical].
// Callers can bound the text length before parsing to limit the cost of reading the coefficient.
func ParseText(s string) (value decimal.Decimal, exponentOutOfRange bool, err error) {
	d, err := decimal.NewFromString(s)

	return d, err != nil && isDecimalExponentOutOfRange(s, err), err
}

func isDecimalExponentOutOfRange(s string, err error) bool {
	msg := err.Error()
	// Match the diagnostic at the end because the parser also echoes the input.
	if strings.HasSuffix(msg, " exceeds MaxDecodeExponent ("+strconv.Itoa(decimal.MaxDecodeExponent)+")") {
		return true
	}

	if !strings.HasSuffix(msg, ": fractional part too long") {
		return false
	}

	// An overflowing written exponent fails before the parser validates the mantissa.
	eIdx := strings.IndexAny(s, "eE")
	if eIdx <= 0 {
		return false
	}

	exp := s[eIdx+1:]
	switch {
	case strings.HasPrefix(exp, "\u2212"):
		exp = exp[len("\u2212"):]
	case len(exp) > 0 && (exp[0] == '+' || exp[0] == '-'):
		exp = exp[1:]
	}

	return exp != "" && strings.Trim(exp, "0123456789") == "" && isDecimalMantissa(s[:eIdx])
}

func isDecimalMantissa(s string) bool {
	switch {
	case strings.HasPrefix(s, "\u2212"):
		s = s[len("\u2212"):]
	case len(s) > 0 && (s[0] == '+' || s[0] == '-'):
		s = s[1:]
	}

	digits, dot := 0, false

	for i := range len(s) {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			digits++
		case c == '.' && !dot:
			dot = true
		default:
			return false
		}
	}

	return digits > 0
}
