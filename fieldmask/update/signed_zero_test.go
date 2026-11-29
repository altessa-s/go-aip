// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/altessa-s/go-aip/fieldbehavior"
	"github.com/altessa-s/go-aip/fieldmask/update"
)

func TestUpdateMaskSignedZero(t *testing.T) {
	t.Parallel()

	md := signedZeroDescriptor(t)
	paths := []string{"double_value", "float_value", "child.double_value", "child.float_value"}
	explicit := &fieldmaskpb.FieldMask{Paths: paths}
	required := update.WithResolver(fieldbehavior.ResolverFunc(func(fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
		if fd.Kind() == protoreflect.FloatKind || fd.Kind() == protoreflect.DoubleKind {
			return []annotations.FieldBehavior{annotations.FieldBehavior_REQUIRED}
		}

		return nil
	}))

	for _, tc := range []struct {
		name     string
		negative bool
		raw      *fieldmaskpb.FieldMask
	}{
		{name: "omitted negative zero", negative: true},
		{name: "omitted positive zero"},
		{name: "explicit negative zero", negative: true, raw: explicit},
		{name: "explicit positive zero", raw: explicit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			value := 0.0
			if tc.negative {
				value = math.Copysign(0, -1)
			}

			req := signedZeroMessage(md, value)
			spec, err := update.NewSpec(req, required)
			require.NoError(t, err)

			var (
				want      []update.ResolvedPath
				wantPaths []string
			)

			if tc.negative || tc.raw != nil {
				wantPaths = paths
				for i, path := range paths {
					index := update.SynthesizedPathIndex
					if tc.raw != nil {
						index = i
					}

					want = append(want, update.ResolvedPath{Path: path, Index: index})
				}
			}

			resolved, err := spec.ResolveMask(req, tc.raw)
			require.NoError(t, err)
			require.Equal(t, want, resolved.Paths())

			violations, err := spec.ValidateResolved(req, resolved)
			require.NoError(t, err)

			if !tc.negative && tc.raw != nil {
				require.Len(t, violations, len(want))

				for i, v := range violations {
					require.Equal(t, want[i], update.ResolvedPath{Path: v.Path, Index: v.Index})
					require.Equal(t, annotations.FieldBehavior_REQUIRED, v.Behavior)
				}

				_, err = spec.Plan(req, tc.raw)
				require.ErrorIs(t, err, update.ErrBehaviorViolation)

				// Without REQUIRED, the explicit selection can write positive zero.
				spec, err = update.NewSpec(req)
				require.NoError(t, err)
			} else {
				require.Empty(t, violations)
			}

			plan, err := spec.Plan(req, tc.raw)
			require.NoError(t, err)
			require.ElementsMatch(t, wantPaths, plan.Paths)

			stored := signedZeroMessage(md, 1)
			if len(plan.Paths) != 0 {
				require.NoError(t, update.MergePaths(stored, req, plan.Paths))
			} else {
				value = 1
			}

			child := md.Fields().ByName("child")
			for _, msg := range []protoreflect.Message{stored, stored.Get(child).Message()} {
				for _, name := range []protoreflect.Name{"double_value", "float_value"} {
					got := msg.Get(md.Fields().ByName(name)).Float()
					require.Equal(t, math.Float64bits(value), math.Float64bits(got), name)
				}
			}
		})
	}
}

func TestOmittedMaskCopiesGeneratedNegativeZero(t *testing.T) {
	t.Parallel()

	negativeZero := math.Copysign(0, -1)
	for _, tc := range []struct {
		name string
		req  proto.Message
	}{
		{name: "double", req: wrapperspb.Double(negativeZero)},
		{name: "float", req: wrapperspb.Float(float32(negativeZero))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mask, err := update.ApplyMask(nil, tc.req)
			require.NoError(t, err)
			require.Equal(t, []string{"value"}, mask.ToPaths())

			out := tc.req.ProtoReflect()
			fd := out.Descriptor().Fields().ByName("value")
			require.Equal(t, math.Float64bits(negativeZero), math.Float64bits(out.Get(fd).Float()))
		})
	}
}

func signedZeroDescriptor(t testing.TB) protoreflect.MessageDescriptor {
	t.Helper()

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: new("signed_zero.proto"), Syntax: new("proto3"), Package: new("signedzero"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("Resource"),
			Field: []*descriptorpb.FieldDescriptorProto{
				{Name: new("double_value"), Number: new(int32(1)), Type: new(descriptorpb.FieldDescriptorProto_TYPE_DOUBLE)},
				{Name: new("float_value"), Number: new(int32(2)), Type: new(descriptorpb.FieldDescriptorProto_TYPE_FLOAT)},
				{Name: new("child"), Number: new(int32(3)), Type: new(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE), TypeName: new(".signedzero.Resource")},
			},
		}},
	}, nil)
	require.NoError(t, err)

	return file.Messages().Get(0)
}

func signedZeroMessage(md protoreflect.MessageDescriptor, value float64) *dynamicpb.Message {
	root := dynamicpb.NewMessage(md)

	child := root.Mutable(md.Fields().ByName("child")).Message()
	for _, msg := range []protoreflect.Message{root, child} {
		msg.Set(md.Fields().ByName("double_value"), protoreflect.ValueOfFloat64(value))
		msg.Set(md.Fields().ByName("float_value"), protoreflect.ValueOfFloat32(float32(value)))
	}

	return root
}
