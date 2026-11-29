// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/altessa-s/go-aip/fieldinfo"
	"github.com/altessa-s/go-aip/fieldmask/update"
)

func TestWriteNormalizerIntegration(t *testing.T) {
	t.Run("immediate", func(t *testing.T) {
		stored := &descriptorpb.FileDescriptorProto{Name: new(rawUUID)}
		req := &descriptorpb.FileDescriptorProto{Name: new(rawUUID), Package: new(rawIP)}
		spec, err := update.NewSpec(req, update.WithImmutableFields("name"))
		require.NoError(t, err)

		patch := sourcePatch(spec, stored, func(m proto.Message, _ update.Plan) {
			requireProtoEqual(t, &descriptorpb.FileDescriptorProto{Name: new(rawUUID), Package: new(wantIP)}, m)
		})
		_, err = patch.Run(t.Context(), req, "", maskOf([]string{"name", "package"}),
			update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
				require.Len(t, values, 1)
				require.Equal(t, "package", values[0].Path)
				normalized, err := fieldinfo.NormalizeValue(annotations.FieldInfo_IPV4, values[0].Value)
				values[0].Value = normalized

				return "package", err
			}))
		require.NoError(t, err)
	})
	t.Run("direct_deferred_plan", func(t *testing.T) {
		req := &descriptorpb.FileDescriptorProto{Package: new(rawIP)}
		stored := &descriptorpb.FileDescriptorProto{Package: new("old")}
		mask := maskOf([]string{"package"})
		pending, err := update.Prepare(mask, req)
		require.NoError(t, err)
		spec, err := update.NewSpec(req)
		require.NoError(t, err)
		ctx := update.ContextWithPlan(t.Context(), pending)
		plan, err := spec.Plan(req, mask, update.WithCurrent(stored), update.WithPlanContext(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"package"}, plan.Paths)

		src := proto.CloneOf(req)
		normalized, err := fieldinfo.NormalizeValue(annotations.FieldInfo_IPV4, src.GetPackage())
		require.NoError(t, err)

		src.Package = new(normalized)
		require.NoError(t, update.MergePaths(stored, src, plan.Paths))
		require.Equal(t, wantIP, stored.GetPackage())
	})
	t.Run("registry", func(t *testing.T) {
		req := normalizationResource(t)
		setNormalizationString(req, "ordinary", "CUSTOM")
		fd := req.Descriptor().Fields().ByName("ordinary")

		var registry fieldinfo.Registry

		custom := fieldinfo.CustomFormat{Validate: func(string) error { return nil }, Normalize: strings.ToLower}
		require.NoError(t, registry.Register("custom", custom))
		require.NoError(t, registry.Assign(fd.FullName(), "custom"))
		checker := fieldinfo.NewChecker(fieldinfo.WithRegistry(&registry))
		want := proto.Clone(req)
		require.NoError(t, checker.Normalize(want))

		spec, err := update.NewSpec(req)
		require.NoError(t, err)

		patch := sourcePatch(spec, req.New().Interface(), func(proto.Message, update.Plan) {})
		out, err := patch.Run(t.Context(), req, "", maskOf([]string{"ordinary"}),
			update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
				for i, value := range values {
					format := fieldinfo.FormatOf(value.Descriptor)
					if fieldinfo.Known(format) {
						var err error

						values[i].Value, err = fieldinfo.NormalizeValue(format, value.Value)
						if err != nil {
							return value.Path, err
						}
					}

					if value.Descriptor.FullName() == fd.FullName() {
						if err := custom.Validate(values[i].Value); err != nil {
							return value.Path, err
						}

						values[i].Value = custom.Normalize(values[i].Value)
					}
				}

				return "", nil
			}))
		require.NoError(t, err)
		require.Equal(t, normalizationString(want.ProtoReflect(), "ordinary"), normalizationString(out.ProtoReflect(), "ordinary"))
	})
}
