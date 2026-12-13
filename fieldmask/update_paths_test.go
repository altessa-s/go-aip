// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package fieldmask_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/sourcecontextpb"
	"google.golang.org/protobuf/types/known/typepb"

	"github.com/altessa-s/go-aip/fieldmask"
)

func TestUpdatePaths(t *testing.T) {
	t.Parallel()

	mutable := []string{"name", "fields", "source_context.file_name"}
	populated := func() []string { return []string{"name"} }

	tests := []struct {
		name string
		mask *fieldmaskpb.FieldMask
		want []string
	}{
		{name: "omitted mask selects the populated paths", mask: nil, want: []string{"name"}},
		{name: "wildcard selects every mutable path", mask: &fieldmaskpb.FieldMask{Paths: []string{"*"}}, want: mutable},
		{name: "empty mask selects nothing", mask: &fieldmaskpb.FieldMask{}, want: []string{}},
		{name: "explicit mask selects its paths", mask: &fieldmaskpb.FieldMask{Paths: []string{"fields"}}, want: []string{"fields"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := fieldmask.UpdatePaths(tt.mask, mutable, populated)
			assert.ElementsMatch(t, tt.want, got)
			assert.NotNil(t, got)
		})
	}
}

func TestUpdatePathsReturnsACopy(t *testing.T) {
	t.Parallel()

	mutable := []string{"name"}
	got := fieldmask.UpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{"*"}}, mutable, nil)
	got[0] = "changed"

	assert.Equal(t, []string{"name"}, mutable)
	assert.Nil(t, fieldmask.UpdatePaths(nil, mutable, nil))
}

func TestSetPaths(t *testing.T) {
	t.Parallel()

	mutable := []string{"name", "fields", "options", "source_context.file_name", "syntax", "unknown", "name.nested"}

	tests := []struct {
		name string
		msg  *typepb.Type
		want []string
	}{
		{name: "nothing set", msg: &typepb.Type{}, want: []string{}},
		{
			name: "set fields in the order of mutable",
			msg:  &typepb.Type{Name: "t", Fields: []*typepb.Field{{Name: "f"}}, Syntax: typepb.Syntax_SYNTAX_EDITIONS},
			want: []string{"name", "fields", "syntax"},
		},
		{
			name: "nested field set",
			msg:  &typepb.Type{SourceContext: &sourcecontextpb.SourceContext{FileName: "a.proto"}},
			want: []string{"source_context.file_name"},
		},
		{
			name: "nested message set without the field",
			msg:  &typepb.Type{SourceContext: &sourcecontextpb.SourceContext{}},
			want: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, fieldmask.SetPaths(tt.msg, mutable)())
		})
	}

	assert.Nil(t, fieldmask.SetPaths(nil, mutable)())
}
