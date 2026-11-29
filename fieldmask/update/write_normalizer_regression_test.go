// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/altessa-s/go-aip/fieldbehavior"
	"github.com/altessa-s/go-aip/fieldinfo"
	"github.com/altessa-s/go-aip/fieldmask/update"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func TestWriteNormalizerEmptyErrorPath(t *testing.T) {
	req := &descriptorpb.FileDescriptorProto{Package: new(rawIP)}
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, &descriptorpb.FileDescriptorProto{}, func(proto.Message, update.Plan) {
		t.Fatal("unexpected save")
	})

	_, err = patch.Run(t.Context(), req, "", maskOf([]string{"package"}),
		update.WithWriteNormalizer(func(context.Context, []update.WriteString) (string, error) {
			return "", context.Canceled
		}))
	require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)
	require.ErrorIs(t, err, context.Canceled)
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource", field.Field)
}

func TestWriteNormalizerSecretMasks(t *testing.T) {
	for _, tt := range []struct {
		name string
		mask *fieldmaskpb.FieldMask
	}{
		{"full", maskOf([]string{"*"})},
		{"omitted", nil},
		{"named", maskOf([]string{"secret"})},
		{"unmasked", maskOf([]string{"ordinary"})},
		{"empty", maskOf([]string{})},
		{"clear", maskOf([]string{"secret"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := normalizationResource(t)
			if tt.name != "clear" {
				setNormalizationString(req, "secret", rawUUID)
			}

			if tt.name == "unmasked" {
				setNormalizationString(req, "ordinary", rawIP)
			}

			if tt.name == "full" {
				setNormalizationString(req, "code", "required")
				setNormalizationString(req, "required_choice", "required")
				setNormalizationString(req, "required_text", "required")
			}

			spec, err := update.NewSpec(req)
			require.NoError(t, err)

			saves, calls := 0, 0
			patch := sourcePatch(spec, req.New().Interface(), func(_ proto.Message, plan update.Plan) {
				saves++
				secret := plan.Secret("secret", new(rawUUID))
				require.NotNil(t, secret)

				if tt.name == "clear" {
					require.Empty(t, *secret)
					return
				}

				require.Equal(t, wantUUID, *secret)
			})
			_, err = patch.Run(t.Context(), req, "", tt.mask,
				update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
					calls++

					for i, value := range values {
						if value.Path != "secret" {
							continue
						}

						format := fieldinfo.FormatOf(value.Descriptor)
						require.Equal(t, annotations.FieldInfo_UUID4, format)
						require.Equal(t, rawUUID, value.Value)
						normalized, normalizeErr := fieldinfo.NormalizeValue(format, value.Value)
						values[i].Value = normalized

						return value.Path, normalizeErr
					}

					t.Error("missing secret")

					return "", nil
				}))
			require.NoError(t, err)

			switch tt.name {
			case "empty":
				require.Zero(t, calls)
				require.Zero(t, saves)
			case "clear":
				require.Zero(t, calls)
				require.Equal(t, 1, saves)
			default:
				require.Equal(t, 1, calls)
				require.Equal(t, 1, saves)
				require.Equal(t, rawUUID, normalizationString(req, "secret"))
			}
		})
	}
}

func TestWriteNormalizerCannotEmptySingularString(t *testing.T) {
	for _, tt := range []struct {
		name, path       string
		create, boundary bool
		required         bool
	}{
		{"update_optional", "code", false, false, true},
		{"create_optional", "code", true, false, true},
		{"update_oneof", "required_choice", false, false, true},
		{"create_oneof", "required_choice", true, false, true},
		{"update_nested", "child.code", false, false, true},
		{"create_nested", "child.code", true, false, true},
		{"update_boundary", "optional_text", false, true, true},
		{"create_boundary", "optional_text", true, true, true},
		{"update_implicit", "ordinary", false, false, false},
		{"update_required_implicit", "required_text", false, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := normalizationResource(t)

			var holder protoreflect.Message = req

			leaf := tt.path
			if parent, name, nested := strings.Cut(tt.path, "."); nested {
				holder = req.Mutable(req.Descriptor().Fields().ByName(protoreflect.Name(parent))).Message()
				leaf = name
			}

			setNormalizationString(holder, protoreflect.Name(leaf), "   ")

			spec, err := update.NewSpec(req)
			require.NoError(t, err)

			var stored proto.Message
			if !tt.create {
				stored = proto.Clone(req)
			}

			patch := sourcePatch(spec, stored, func(proto.Message, update.Plan) {
				t.Error("unexpected save")
			})
			patch.Create = func(_ context.Context, m proto.Message) (proto.Message, error) {
				t.Error("unexpected create")
				return m, nil
			}
			mask := maskOf([]string{tt.path})
			ctx := t.Context()

			if tt.boundary {
				pending, prepareErr := update.Prepare(mask, req, update.WithResolver(fieldbehavior.ResolverFunc(
					func(fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
						if fd.Name() == "optional_text" {
							return []annotations.FieldBehavior{annotations.FieldBehavior_REQUIRED}
						}

						return nil
					})))
				require.NoError(t, prepareErr)

				ctx = update.ContextWithPlan(ctx, pending)
			}

			calls := 0
			_, err = patch.Run(ctx, req, "", mask, update.WithAllowMissing(tt.create),
				update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
					calls++

					require.Len(t, values, 1)
					require.Equal(t, tt.path, values[0].Path)
					values[0].Value = strings.TrimSpace(values[0].Value)

					return "", nil
				}))

			require.Equal(t, 1, calls)
			require.ErrorIs(t, err, coreerrs.ErrInvalidArgument)

			if tt.required {
				require.ErrorIs(t, err, update.ErrBehaviorViolation)
			}

			field, ok := errors.AsType[*coreerrs.FieldError](err)
			require.True(t, ok)
			require.Equal(t, "resource."+tt.path, field.Field)
			require.Equal(t, "   ", normalizationString(holder, protoreflect.Name(leaf)))
		})
	}
}

func TestWriteNormalizerOpaqueMessages(t *testing.T) {
	req := normalizationResource(t)
	for _, value := range []struct {
		name protoreflect.Name
		msg  proto.Message
	}{
		{"title", wrapperspb.String("foo")},
		{"empty_title", wrapperspb.String("")},
		{"blank_title", wrapperspb.String("   ")},
		{"details", &anypb.Any{TypeUrl: "type.googleapis.com/example.Resource", Value: []byte{1}}},
		{"mask", maskOf([]string{"ordinary"})},
		{"struct_data", &structpb.Struct{Fields: map[string]*structpb.Value{"key": structpb.NewStringValue("raw")}}},
		{"value_data", structpb.NewStringValue("raw")},
		{"list_data", &structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("raw")}}},
		{"timestamp", &timestamppb.Timestamp{Seconds: 1}},
		{"duration", &durationpb.Duration{Seconds: 1}},
	} {
		fd := req.Descriptor().Fields().ByName(value.name)
		req.Set(fd, protoreflect.ValueOfMessage(value.msg.ProtoReflect()))
	}
	// Force the hook to run so a silent omission of all candidates cannot pass.
	setNormalizationString(req, "ordinary", "raw")
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, req.New().Interface(), func(proto.Message, update.Plan) {})
	calls := 0
	out, err := patch.Run(t.Context(), req, "", nil,
		update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
			calls++

			var paths []string
			for _, value := range values {
				paths = append(paths, value.Path)
			}

			require.Equal(t, []string{"ordinary"}, paths)

			values[0].Value = "canonical"

			return "", nil
		}))
	require.NoError(t, err)
	require.Equal(t, 1, calls)

	want := proto.Clone(req).ProtoReflect()
	setNormalizationString(want, "ordinary", "canonical")
	requireProtoEqual(t, want.Interface(), out)
}

func TestWriteNormalizerImmediateParentAndPresence(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		validateOnly, atomic bool
	}{
		{name: "save"},
		{name: "validate_only", validateOnly: true},
		{name: "atomic_save", atomic: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := normalizationResource(t)
			stored := req.New().Interface().ProtoReflect()
			child := req.Mutable(req.Descriptor().Fields().ByName("child")).Message()
			currentChild := stored.Mutable(stored.Descriptor().Fields().ByName("child")).Message()

			setNormalizationString(child, "ordinary", rawIP)
			setNormalizationString(child, "pinned", rawUUID)
			setNormalizationString(currentChild, "pinned", rawUUID)
			setNormalizationString(child, "output", "untrusted")
			setNormalizationString(currentChild, "output", "server")
			setNormalizationString(child, "code", "required")
			setNormalizationString(req, "optional_text", "")
			setNormalizationString(req, "choice_text", "   ")
			payload := req.Descriptor().Fields().ByName("payload")
			req.Set(payload, protoreflect.ValueOfBytes([]byte(rawIP)))
			want := proto.Clone(req).ProtoReflect()
			wantChild := want.Mutable(want.Descriptor().Fields().ByName("child")).Message()
			setNormalizationString(wantChild, "ordinary", wantIP)

			if tt.atomic {
				wantChild.Clear(wantChild.Descriptor().Fields().ByName("output"))
			} else {
				setNormalizationString(wantChild, "output", "server")
			}

			setNormalizationString(want, "optional_text", "present")
			setNormalizationString(want, "choice_text", "")

			var options []update.Option
			if tt.atomic {
				options = append(options, atomicNames("normalization.Child"))
			}

			spec, err := update.NewSpec(req, options...)
			require.NoError(t, err)

			saves, calls := 0, 0
			patch := sourcePatch(spec, stored.Interface(), func(m proto.Message, _ update.Plan) {
				saves++

				requireProtoEqual(t, want.Interface(), m)
			})
			mask := maskOf([]string{"child", "optional_text", "choice_text", "payload"})
			out, err := patch.Run(t.Context(), req, "", mask, update.WithValidateOnly(tt.validateOnly),
				update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
					calls++

					require.Len(t, values, 4)
					require.Equal(t, []string{"optional_text", "choice_text", "child.code", "child.ordinary"},
						[]string{values[0].Path, values[1].Path, values[2].Path, values[3].Path})
					require.Empty(t, values[0].Value)
					values[0].Value = "present"
					values[1].Value = ""
					values[3].Value = wantIP

					return "", nil
				}))
			require.NoError(t, err)
			requireProtoEqual(t, want.Interface(), out)
			require.Equal(t, 1, calls)
			require.Equal(t, map[bool]int{false: 1, true: 0}[tt.validateOnly], saves)
		})
	}
}

func TestWriteNormalizerUnsetAllocations(t *testing.T) {
	req := &descriptorpb.FileDescriptorProto{Package: new(rawIP)}
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	patch := sourcePatch(spec, &descriptorpb.FileDescriptorProto{}, func(proto.Message, update.Plan) {})
	mask := maskOf([]string{"package"})
	ctx := t.Context()
	allocs := testing.AllocsPerRun(100, func() {
		_, err := patch.Run(ctx, req, "", mask)
		if err != nil {
			t.Fatal(err)
		}
	})
	require.LessOrEqual(t, allocs, float64(noHookAllocationBudget), "allocations per run without a hook")
}

func TestWriteNormalizerSkipsNoEligibleStrings(t *testing.T) {
	req := normalizationResource(t)
	setNormalizationString(req, "output", "untrusted")
	spec, err := update.NewSpec(req)
	require.NoError(t, err)

	saves := 0
	stored := req.New().Interface().ProtoReflect()
	setNormalizationString(stored, "choice_text", "clear this")
	setNormalizationString(stored, "output", "server")
	patch := sourcePatch(spec, stored.Interface(), func(proto.Message, update.Plan) { saves++ })
	out, err := patch.Run(t.Context(), req, "", maskOf([]string{"choice_text", "output"}),
		update.WithWriteNormalizer(func(context.Context, []update.WriteString) (string, error) {
			t.Fatal("unexpected normalization")
			return "", nil
		}))
	require.NoError(t, err)
	require.Equal(t, 1, saves, "clearing an unset string still writes")
	require.Empty(t, normalizationString(out.ProtoReflect(), "choice_text"))
	require.Equal(t, "server", normalizationString(out.ProtoReflect(), "output"))
}

// normalizationResource builds a proto3 fixture with real and synthetic oneofs.
func normalizationResource(t *testing.T) *dynamicpb.Message {
	t.Helper()

	str := descriptorpb.FieldDescriptorProto_TYPE_STRING
	msg := descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	field := func(name string, number int32, kind descriptorpb.FieldDescriptorProto_Type, behaviors ...annotations.FieldBehavior) *descriptorpb.FieldDescriptorProto {
		fd := &descriptorpb.FieldDescriptorProto{Name: new(name), Number: new(number), Type: kind.Enum()}
		if len(behaviors) > 0 {
			fd.Options = &descriptorpb.FieldOptions{}
			proto.SetExtension(fd.Options, annotations.E_FieldBehavior, behaviors)
		}

		return fd
	}
	message := func(name string, number int32, typeName string) *descriptorpb.FieldDescriptorProto {
		fd := field(name, number, msg)
		fd.TypeName = new(typeName)

		return fd
	}
	required := annotations.FieldBehavior_REQUIRED
	output := annotations.FieldBehavior_OUTPUT_ONLY
	code := field("code", 1, str, required)
	code.Proto3Optional, code.OneofIndex = new(true), new(int32(2))
	optional := field("optional_text", 4, str)
	optional.Proto3Optional, optional.OneofIndex = new(true), new(int32(3))
	choice := field("choice_text", 5, str)
	inactive := field("inactive_text", 6, str)
	requiredChoice := field("required_choice", 7, str, required)
	choice.OneofIndex, inactive.OneofIndex, requiredChoice.OneofIndex = new(int32(0)), new(int32(0)), new(int32(1))
	secret := field("secret", 3, str, annotations.FieldBehavior_INPUT_ONLY)
	proto.SetExtension(secret.Options, annotations.E_FieldInfo, &annotations.FieldInfo{Format: annotations.FieldInfo_UUID4})
	root := &descriptorpb.DescriptorProto{
		Name: new("Resource"),
		OneofDecl: []*descriptorpb.OneofDescriptorProto{
			{Name: new("choice")}, {Name: new("required_group")}, {Name: new("_code")}, {Name: new("_optional_text")},
		},
		Field: []*descriptorpb.FieldDescriptorProto{
			code, field("ordinary", 2, str), secret, optional, choice, inactive, requiredChoice,
			field("payload", 8, descriptorpb.FieldDescriptorProto_TYPE_BYTES), field("output", 9, str, output),
			message("title", 10, ".google.protobuf.StringValue"), message("empty_title", 11, ".google.protobuf.StringValue"),
			message("blank_title", 12, ".google.protobuf.StringValue"), message("details", 13, ".google.protobuf.Any"),
			message("mask", 14, ".google.protobuf.FieldMask"), message("struct_data", 15, ".google.protobuf.Struct"),
			message("value_data", 16, ".google.protobuf.Value"), message("list_data", 17, ".google.protobuf.ListValue"),
			message("timestamp", 18, ".google.protobuf.Timestamp"), message("duration", 19, ".google.protobuf.Duration"),
			message("child", 20, ".normalization.Child"), field("required_text", 21, str, required),
		},
	}
	childCode := proto.CloneOf(code)
	childCode.OneofIndex = new(int32(0))
	child := &descriptorpb.DescriptorProto{
		Name:      new("Child"),
		OneofDecl: []*descriptorpb.OneofDescriptorProto{{Name: new("_code")}},
		Field: []*descriptorpb.FieldDescriptorProto{
			childCode, field("ordinary", 2, str), field("pinned", 3, str, annotations.FieldBehavior_IMMUTABLE),
			field("output", 4, str, output),
		},
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: new("normalization.proto"), Package: new("normalization"), Syntax: new("proto3"),
		Dependency: []string{"google/api/field_behavior.proto", "google/api/field_info.proto",
			"google/protobuf/wrappers.proto", "google/protobuf/any.proto", "google/protobuf/field_mask.proto",
			"google/protobuf/struct.proto", "google/protobuf/timestamp.proto", "google/protobuf/duration.proto"},
		MessageType: []*descriptorpb.DescriptorProto{root, child},
	}, protoregistry.GlobalFiles)
	require.NoError(t, err)

	return dynamicpb.NewMessage(file.Messages().ByName("Resource"))
}

func setNormalizationString(m protoreflect.Message, name protoreflect.Name, value string) {
	m.Set(m.Descriptor().Fields().ByName(name), protoreflect.ValueOfString(value))
}

func normalizationString(m protoreflect.Message, name protoreflect.Name) string {
	return m.Get(m.Descriptor().Fields().ByName(name)).String()
}
