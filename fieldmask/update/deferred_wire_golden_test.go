// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/altessa-s/go-aip/fieldmask/update"
)

func TestDeferredWriteWireGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		gold string
	}{
		{"update", "0a046b65657012036e65771a0673746f726564"},
		{"allow_missing", "0a046b65657012036e65771a05696e707574"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &descriptorpb.FileDescriptorProto{
				Name: new("keep"), Package: new("new"), Dependency: []string{"input"}, Syntax: new("ignored"),
			}
			raw := maskOf([]string{"package"})
			pending, err := update.Prepare(raw, req, sourcePolicy{ignored: "syntax"}.options()...)
			require.NoError(t, err)
			spec, err := update.NewSpec(req)
			require.NoError(t, err)

			var stored proto.Message

			create := tc.name == "allow_missing"
			if !create {
				stored = &descriptorpb.FileDescriptorProto{Name: new("keep"), Package: new("old"), Dependency: []string{"stored"}}
			}

			patch := sourcePatch(spec, stored, func(proto.Message, update.Plan) {})
			patch.Create = func(_ context.Context, m proto.Message) (proto.Message, error) { return m, nil }
			out, err := patch.Run(update.ContextWithPlan(t.Context(), pending), req, "", pending.Mask().ToProtoFieldMask(),
				update.WithAllowMissing(create))
			require.NoError(t, err)
			wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(out)
			require.NoError(t, err)
			require.Equal(t, tc.gold, hex.EncodeToString(wire))
		})
	}
}
