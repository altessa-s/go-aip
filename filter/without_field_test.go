// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package filter_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/altessa-s/go-aip/filter"

	filterparser "github.com/altessa-s/go-aip/filter/parser"
)

func TestWithoutField(t *testing.T) {
	t.Parallel()

	p, err := filterparser.New()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		expr      string
		field     string
		want      string
		blockedBy filter.Operator
		invalid   bool
	}{
		{name: "empty input", field: "status"},
		{name: "all removed", expr: `status == "open" && (status.code == 1 && status.code.detail == 2)`, field: "status"},
		{name: "root conjunct", expr: `(status == "open")`, field: "status"},
		{name: "both sides", expr: `status == "open" && (owner == "me" && status.code == 1)`, field: "status", want: `owner == "me"`},
		{
			name:  "nested path boundary",
			expr:  `a.b == 1 && a.b.c == 2 && (a == 3 && a.bc == 4 && a.B == 5)`,
			field: "a.b",
			want:  `a == 3 && a.bc == 4 && a.B == 5`,
		},
		{name: "right operand", expr: `fallback == status && owner == "me"`, field: "status", want: `owner == "me"`},
		{name: "presence and size", expr: `has(status.code) && status.tags.size() > 0`, field: "status"},
		{name: "call argument", expr: `name.contains(status.label) && priority > 2`, field: "status", want: `priority > 2`},
		{name: "membership element", expr: `name in ["open", status.label] && active`, field: "status", want: `active`},
		{name: "boolean identifier", expr: `status && active`, field: "status", want: `active`},
		{name: "literal value", expr: `name == "status"`, field: "status", want: `name == "status"`},
		{
			name:  "unrelated OR and NOT remain grouped",
			expr:  `(active || owner == "me") && (status == "open" && !archived)`,
			field: "status",
			want:  `(active || owner == "me") && !archived`,
		},
		{name: "OR with mixed fields", expr: `status == "open" || active`, field: "status", blockedBy: filter.OpOr},
		{name: "OR with only target fields", expr: `status == "open" || status == "closed"`, field: "status", blockedBy: filter.OpOr},
		{name: "OR nested in AND", expr: `status == "open" && (active || status.code == 1)`, field: "status", blockedBy: filter.OpOr},
		{name: "NOT", expr: `active && !(status == "open")`, field: "status", blockedBy: filter.OpNot},
		{name: "NOT around OR", expr: `!(active || status)`, field: "status", blockedBy: filter.OpNot},
		{name: "OR inside comparison", expr: `(status || active) == true`, field: "status", blockedBy: filter.OpOr},
		{name: "unrelated OR inside matching conjunct", expr: `status == (active || archived)`, field: "status"},
		{name: "empty field", expr: `active`, invalid: true},
		{name: "invalid path", expr: `active`, field: "a..b", invalid: true},
		{name: "wildcard", field: "status.*", invalid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var root, want filter.Node
			if tc.expr != "" {
				root = p.MustParse(tc.expr)
			}

			if tc.want != "" {
				want = p.MustParse(tc.want)
			}

			before, err := filter.Clone(root)
			if err != nil {
				t.Fatal(err)
			}

			got, err := filter.WithoutField(root, tc.field)
			if !reflect.DeepEqual(root, before) {
				t.Fatalf("input changed for %q", tc.expr)
			}

			if tc.invalid {
				if got != nil || !errors.Is(err, filter.ErrInvalidExpression) {
					t.Fatalf("WithoutField(%q, %q) = %v, %v, want nil and ErrInvalidExpression", tc.expr, tc.field, got, err)
				}

				return
			}

			if tc.blockedBy != 0 {
				blocked, ok := errors.AsType[*filter.FieldRemovalError](err)
				if got != nil || !ok || blocked.Field != tc.field || blocked.Operator != tc.blockedBy {
					t.Fatalf("WithoutField(%q, %q) = %v, %v, want nil and FieldRemovalError for %s", tc.expr, tc.field, got, err, tc.blockedBy)
				}

				return
			}

			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("WithoutField(%q, %q) = %#v, %v, want AST of %q", tc.expr, tc.field, got, err, tc.want)
			}

			again, err := filter.WithoutField(got, tc.field)
			if err != nil || !reflect.DeepEqual(again, got) {
				t.Fatalf("second WithoutField(%q, %q) = %#v, %v, want %#v", tc.expr, tc.field, again, err, got)
			}
		})
	}
}

func BenchmarkWithoutField(b *testing.B) {
	p, err := filterparser.New()
	if err != nil {
		b.Fatal(err)
	}

	root := p.MustParse(`tenant == "t1" && (status == "open" && status.detail.code in [1, 2]) && (active || priority > 5) && !archived`)

	b.ReportAllocs()

	for b.Loop() {
		_, err := filter.WithoutField(root, "status")
		if err != nil {
			b.Fatal(err)
		}
	}
}
