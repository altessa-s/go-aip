// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/altessa-s/go-aip/fieldinfo"
	"github.com/altessa-s/go-aip/fieldmask/update"

	pb "github.com/altessa-s/go-aip/internal/proto/gen/fieldinfotest/v1"
	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

const (
	rawUUID  = "F47AC10B-58CC-4372-A567-0E02B2C3D479"
	wantUUID = "f47ac10b-58cc-4372-a567-0e02b2c3d479"
	rawIP    = "001.022.233.040"
	wantIP   = "1.22.233.40"
)

func TestDeferredWriteNormalizer(t *testing.T) {
	ctx := t.Context()
	req := &descriptorpb.FileDescriptorProto{
		Name: new(rawUUID), Package: new(rawIP), Dependency: []string{"2001:0DB8:0::0"},
	}
	stored := &descriptorpb.FileDescriptorProto{Name: new(rawUUID), Package: new("192.0.2.5"), Dependency: []string{"2001:0DB8:0::1"}}
	raw := maskOf([]string{"name", "package"})
	pending, err := update.Prepare(raw, req, update.WithImmutableFields("name"))
	require.NoError(t, err)
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, stored, func(_ proto.Message, _ update.Plan) {})
	bound := update.ContextWithPlan(ctx, pending)

	type key struct{}

	bound = context.WithValue(bound, key{}, "request context")
	calls := 0
	opt := update.WithWriteNormalizer(func(ctx context.Context, values []update.WriteString) (string, error) {
		calls++

		require.Equal(t, "request context", ctx.Value(key{}))
		require.Len(t, values, 1)
		require.Equal(t, "package", values[0].Path)
		require.Equal(t, protoreflect.Name("package"), values[0].Descriptor.Name())
		require.Equal(t, rawIP, values[0].Value)

		normalized, err := fieldinfo.NormalizeValue(annotations.FieldInfo_IPV4, values[0].Value)
		values[0] = update.WriteString{Path: "name", Value: normalized}

		return "package", err
	})

	// Reuse the captured plan after the handler request has been republished.
	for range 2 {
		out, err := patch.Run(bound, req, "", pending.Mask().ToProtoFieldMask(), opt)
		require.NoError(t, err)
		requireProtoEqual(t, &descriptorpb.FileDescriptorProto{
			Name: new(rawUUID), Package: new(wantIP), Dependency: stored.Dependency,
		}, out)
		require.Equal(t, rawIP, req.GetPackage())
	}

	require.Equal(t, 2, calls)
	require.Equal(t, "192.0.2.5", stored.GetPackage())
}

func TestDeferredWriteNormalizerCannotHideProtectedChange(t *testing.T) {
	req := &descriptorpb.FileDescriptorProto{Name: new(rawUUID), Package: new(rawIP)}
	stored := &descriptorpb.FileDescriptorProto{Name: new(wantUUID)}
	raw := maskOf([]string{"name", "package"})
	pending, err := update.Prepare(raw, req, update.WithImmutableFields("name"))
	require.NoError(t, err)
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, stored, func(proto.Message, update.Plan) { t.Fatal("unexpected save") })
	opt := update.WithWriteNormalizer(func(context.Context, []update.WriteString) (string, error) {
		t.Fatal("normalizing the UUID here would hide the original protected change")

		return "", nil
	})

	_, err = patch.Run(update.ContextWithPlan(t.Context(), pending), req, "", raw, opt)
	require.ErrorIs(t, err, update.ErrProtectedField)
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.name", field.Field)
}

func TestDeferredWriteNormalizerAllowMissing(t *testing.T) {
	for _, validateOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "validate_only"}[validateOnly], func(t *testing.T) {
			req := &pb.Host{
				Uid: rawUUID, Ipv4Address: rawIP, Ipv6Address: "boundary output", RequestId: "spec output",
				DnsServers: []string{"2001:0DB8:0::0"}, Peers: map[string]string{"edge.local": "2001:0DB8:0::1"},
			}

			raw := maskOf([]string{"ipv4_address"})
			pending, err := update.Prepare(raw, req, sourcePolicy{ignored: "ipv6_address"}.options()...)
			require.NoError(t, err)
			spec, err := update.NewSpec(req)
			require.NoError(t, err)

			patch := sourcePatch(spec, nil, func(proto.Message, update.Plan) { t.Fatal("unexpected save") })
			creates := 0
			patch.Create = func(_ context.Context, m proto.Message) (proto.Message, error) {
				creates++

				return m, nil
			}

			calls := 0
			opt := update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
				calls++

				require.Len(t, values, 4)
				require.Equal(t, "peers.`edge.local`", values[3].Path)

				for i, v := range values {
					format := fieldinfo.FormatOf(v.Descriptor)
					require.True(t, fieldinfo.Known(format))

					var err error

					values[i].Value, err = fieldinfo.NormalizeValue(format, v.Value)
					if err != nil {
						return v.Path, err
					}
				}

				return "", nil
			})

			out, err := patch.Run(update.ContextWithPlan(t.Context(), pending), req, "", pending.Mask().ToProtoFieldMask(),
				update.WithAllowMissing(true), update.WithValidateOnly(validateOnly), opt)
			require.NoError(t, err)
			require.Equal(t, 1, calls)

			wantCreates := 1
			if validateOnly {
				wantCreates = 0
			}

			require.Equal(t, wantCreates, creates)
			requireProtoEqual(t, &pb.Host{
				Uid: wantUUID, Ipv4Address: wantIP,
				DnsServers: []string{"2001:db8::"}, Peers: map[string]string{"edge.local": "2001:db8::1"},
			}, out)
		})
	}
}

func TestDeferredWriteNormalizerError(t *testing.T) {
	req := &descriptorpb.FileDescriptorProto{Package: new(rawIP), Dependency: []string{"bad address"}}
	raw := maskOf([]string{"package", "dependency"})
	pending, err := update.Prepare(raw, req)
	require.NoError(t, err)
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	stored := &descriptorpb.FileDescriptorProto{Package: new("192.0.2.5")}
	patch := sourcePatch(spec, stored, func(proto.Message, update.Plan) { t.Fatal("unexpected save") })
	before := proto.Clone(req)
	cause := errors.New("invalid address")
	bound := update.ContextWithPlan(t.Context(), pending)
	_, err = patch.Run(bound, req, "", raw, update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
		require.Len(t, values, 2)

		values[0].Value = wantIP

		return values[1].Path, cause
	}))
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)
	require.ErrorIs(t, err, cause)
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.dependency.0", field.Field)
	requireProtoEqual(t, before, req)
	require.Equal(t, "192.0.2.5", stored.GetPackage())

	out, err := patch.Run(bound, req, "", raw, update.WithValidateOnly(true))
	require.NoError(t, err)
	requireProtoEqual(t, before, out)
}

func TestDeferredWriteNormalizerPartialCollections(t *testing.T) {
	md := collectionDescriptor(t)
	req := collectionRoot(md, map[string]map[string]string{
		"edge.local": {"pinned": rawUUID, "note": rawIP},
		"other":      {"pinned": rawUUID, "note": "invalid unselected input"},
	}, []map[string]string{{"pinned": rawUUID, "note": rawIP}}, nil)
	stored := collectionRoot(md, map[string]map[string]string{
		"edge.local": {"pinned": rawUUID, "note": "192.0.2.1"},
		"other":      {"pinned": rawUUID, "note": "192.000.002.002"},
	}, []map[string]string{{"pinned": rawUUID, "note": "192.0.2.3"}}, nil)
	raw := maskOf([]string{"items.`edge.local`", "list.*.note"})
	pending, err := update.Prepare(raw, req)
	require.NoError(t, err)
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, stored, func(proto.Message, update.Plan) {})
	opt := update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
		require.Len(t, values, 2)
		require.Equal(t, "items.`edge.local`.note", values[0].Path)
		require.Equal(t, "list.0.note", values[1].Path)

		for i, v := range values {
			var err error

			values[i].Value, err = fieldinfo.NormalizeValue(annotations.FieldInfo_IPV4, v.Value)
			if err != nil {
				return v.Path, err
			}
		}

		return "", nil
	})
	out, err := patch.Run(update.ContextWithPlan(t.Context(), pending), req, "", raw, opt)
	require.NoError(t, err)
	requireProtoEqual(t, collectionRoot(md, map[string]map[string]string{
		"edge.local": {"pinned": rawUUID, "note": wantIP},
		"other":      {"pinned": rawUUID, "note": "192.000.002.002"},
	}, []map[string]string{{"pinned": rawUUID, "note": wantIP}}, nil), out)
}

func TestDeferredWriteNormalizerConcurrentReplay(t *testing.T) {
	req := &descriptorpb.FileDescriptorProto{Package: new(rawIP)}
	raw := maskOf([]string{"package"})
	pending, err := update.Prepare(raw, req)
	require.NoError(t, err)
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, &descriptorpb.FileDescriptorProto{}, func(proto.Message, update.Plan) {
		t.Error("unexpected save")
	})
	bound := update.ContextWithPlan(t.Context(), pending)
	cause := errors.New("refuse publication")
	before := proto.Clone(req)

	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()

			// Each execution fails before publishing to the shared bound request.
			opt := update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
				require.Len(t, values, 1)
				require.Equal(t, rawIP, values[0].Value)

				values[0].Value = wantIP

				return values[0].Path, cause
			})
			_, err := patch.Run(bound, req, "", raw, opt)
			require.ErrorIs(t, err, cause)
			requireProtoEqual(t, before, req)
		})
	}
}
