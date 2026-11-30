// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

	"github.com/altessa-s/go-aip/fieldbehavior"
	"github.com/altessa-s/go-aip/fieldmask"
	"github.com/altessa-s/go-aip/fieldmask/update"

	pb "github.com/altessa-s/go-aip/internal/proto/gen/fieldbehaviortest/v1"
	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

func jsonPathResource(t testing.TB) *dynamicpb.Message {
	t.Helper()

	field := func(name string, number int32, message string) *descriptorpb.FieldDescriptorProto {
		fd := &descriptorpb.FieldDescriptorProto{
			Name: new(name), Number: new(number), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
		}
		if message != "" {
			fd.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
			fd.TypeName = new(message)
		}

		return fd
	}
	alias := field("another_field", 7, "")
	alias.JsonName = new("legacy_name")
	legacy := field("legacy_name", 6, "")
	legacy.JsonName = new("legacyName")
	longJSON := field("short", 8, "")
	longJSON.JsonName = new("muchLongerJSONName")
	repeated := field("repeated_setting", 10, ".jsonpaths.General")
	repeated.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	shortJSON := field("very_long_declared_name", 11, "")
	shortJSON.JsonName = new("a")
	sharedA, sharedB := field("shared_a", 12, ""), field("shared_b", 13, "")
	sharedA.JsonName, sharedB.JsonName = new("dup"), new("dup")
	labels := field("label_values", 19, ".jsonpaths.Resource.LabelValuesEntry")
	labels.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: new("json_paths.proto"), Package: new("jsonpaths"), Syntax: new("proto3"),
		Dependency: []string{"google/protobuf/timestamp.proto", "google/protobuf/struct.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: new("Resource"), NestedType: []*descriptorpb.DescriptorProto{
				{Name: new("LabelValuesEntry"), Options: &descriptorpb.MessageOptions{MapEntry: new(true)},
					Field: []*descriptorpb.FieldDescriptorProto{field("key", 1, ""), field("value", 2, "")}},
			}, Field: []*descriptorpb.FieldDescriptorProto{
				field("general", 1, ".jsonpaths.General"), field("server_note", 2, ""),
				field("update_time", 3, ".google.protobuf.Timestamp"), field("general_settings", 4, ".jsonpaths.General"),
				field("extra_data", 5, ".google.protobuf.Struct"), legacy, alias, longJSON, field("legacyCamel", 9, ""), repeated, shortJSON,
				sharedA, sharedB, field("foo_1", 14, ""), field("foo1", 15, ""),
				field("a_b", 16, ""), field("aB", 17, ""), field("next_resource", 18, ".jsonpaths.Resource"), labels,
			}},
			{Name: new("General"), Field: []*descriptorpb.FieldDescriptorProto{field("time_zone", 1, ""), field("retention_days", 2, "")}},
		},
	}, protoregistry.GlobalFiles)
	require.NoError(t, err)

	return dynamicpb.NewMessage(file.Messages().Get(0))
}

func jsonPathOutputOnly() update.Option {
	return update.WithResolver(fieldbehavior.ResolverFunc(func(fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
		if fd.Name() == "server_note" {
			return []annotations.FieldBehavior{annotations.FieldBehavior_OUTPUT_ONLY}
		}

		return nil
	}))
}

func TestResolveMaskJSONPathNames(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	for _, tc := range []struct {
		name string
		raw  []string
		opts []update.Option
		want string
		err  error
		at   int
	}{
		{name: "JSON child", raw: []string{"general.timeZone"}, want: "general.time_zone"},
		{name: "mixed segments", raw: []string{"generalSettings.time_zone"}, want: "general_settings.time_zone"},
		{name: "second field outside list", raw: []string{"general.timeZone", "serverNote"}, err: fieldmask.ErrInvalidPath, at: 1},
		{name: "output only", raw: []string{"general.timeZone", "serverNote"}, opts: []update.Option{jsonPathOutputOnly()}, err: fieldmask.ErrInvalidPath, at: 1},
		{name: "atomic", raw: []string{"general.timeZone", "updateTime.seconds"}, err: fieldmask.ErrInvalidPath, at: 1},
		{name: "duplicate", raw: []string{"general.timeZone", "general.time_zone"}, want: "general.time_zone"},
		{name: "duplicate reversed", raw: []string{"general.time_zone", "general.timeZone"}, want: "general.time_zone"},
		{name: "quoted JSON field", raw: []string{"general.`timeZone`"}, err: fieldmask.ErrInvalidPath},
		{name: "quoted declared field", raw: []string{"general.`time_zone`"}, err: fieldmask.ErrInvalidPath},
		{name: "invalid spelling after duplicate", raw: []string{"general.time_zone", "general.TimeZone"}, err: fieldmask.ErrInvalidPath, at: 1},
		{name: "ambiguous JSON name", raw: []string{"dup"}, opts: []update.Option{update.WithAllowedPaths("shared_a", "shared_b")}, err: fieldmask.ErrInvalidPath},
		{name: "no case folding", raw: []string{"general.TimeZone"}, err: fieldmask.ErrInvalidPath},
		{name: "no snake case guessing", raw: []string{"legacy_camel"}, err: fieldmask.ErrInvalidPath},
		{name: "off", raw: []string{"general.timeZone"}, opts: []update.Option{update.WithJSONPathNames(false)}, err: fieldmask.ErrInvalidPath},
		{name: "proto name wins", raw: []string{"legacy_name"}, opts: []update.Option{update.WithAllowedPaths("legacy_name")}, want: "legacy_name"},
		{name: "shadowed JSON name", raw: []string{"legacy_name"}, opts: []update.Option{update.WithAllowedPaths("another_field")}, err: fieldmask.ErrInvalidPath},
		{name: "explicit JSON name", raw: []string{"muchLongerJSONName"}, opts: []update.Option{update.WithAllowedPaths("short")}, want: "short"},
		{name: "raw byte limit", raw: []string{"muchLongerJSONName"}, opts: []update.Option{
			update.WithAllowedPaths("short"), update.WithMaxPathLength(5),
		}, err: fieldmask.ErrMaxPathLengthExceeded},
		{name: "expansion limit", raw: []string{"generalSettings"}, opts: []update.Option{
			update.WithAllowedPaths("general_settings"), update.WithMaxPaths(1),
		}, err: fieldmask.ErrMaxPathsExceeded},
		{name: "duplicate counts toward raw limit", raw: []string{"general.timeZone", "general.time_zone"}, opts: []update.Option{
			update.WithMaxPaths(1),
		}, err: fieldmask.ErrMaxPathsExceeded, at: -1},
		{name: "wildcard must stand alone", raw: []string{"general.timeZone", "*"}, err: fieldmask.ErrWildcardNotAlone, at: 1},
		{name: "raw depth limit", raw: []string{"extraData.someKey.timeZone"}, opts: []update.Option{
			update.WithAllowedPaths("extra_data.someKey"), update.WithMaxPathDepth(2),
		}, err: fieldmask.ErrMaxPathDepthExceeded},
		{name: "strict dynamic tail", raw: []string{"extraData.someKey.timeZone"}, opts: []update.Option{
			update.WithAllowedPaths("extra_data.someKey"), update.WithStrictDynamicPaths(true),
		}, err: fieldmask.ErrInvalidPath},
		{name: "dynamic key unchanged", raw: []string{"extraData.someKey"}, opts: []update.Option{
			update.WithAllowedPaths("extra_data.someKey"), update.WithStrictDynamicPaths(true),
		}, want: "extra_data.someKey"},
		{name: "dynamic key does not alias", raw: []string{"extraData.someKey"}, opts: []update.Option{
			update.WithAllowedPaths("extra_data.some_key"),
		}, err: fieldmask.ErrInvalidPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := append([]update.Option{
				update.WithJSONPathNames(true),
				update.WithAllowedPaths("general.time_zone", "general.retention_days", "general_settings.time_zone", "legacyCamel"),
			}, tc.opts...)
			spec, err := update.NewSpec(resource, opts...)
			require.NoError(t, err)

			mask := maskOf(tc.raw)

			resolved, err := spec.ResolveMask(resource, mask)
			if tc.err != nil {
				raw := ""
				if tc.at >= 0 {
					raw = tc.raw[tc.at]
				}

				assertJSONPathError(t, err, tc.err, tc.at, raw)

				return
			}

			require.NoError(t, err)
			require.Equal(t, []update.ResolvedPath{{Path: tc.want, Index: 0}}, resolved.Paths())
			require.Equal(t, tc.raw, mask.GetPaths())
		})
	}
}

func assertJSONPathError(t testing.TB, err, cause error, index int, raw string) {
	t.Helper()

	require.ErrorIs(t, err, cause)
	path, ok := errors.AsType[*update.MaskPathError](err)
	require.True(t, ok)
	require.Equal(t, index, path.Index)
	require.Equal(t, raw, path.Path)

	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)

	want := "updateMask"
	if index >= 0 {
		want = fmt.Sprintf("updateMask.paths[%d]", index)
	}

	require.Equal(t, want, field.Field)
}

func TestResolveMaskJSONPathNamesPreservesAllowList(t *testing.T) {
	t.Parallel()

	account, dynamic := &pb.Account{}, jsonPathResource(t)
	for _, tc := range []struct {
		name     string
		resource proto.Message
		allowed  []string
		raw      string
	}{
		{"scalar map wildcard and concrete key", account, []string{"attributes.*"}, "attributes.some_key"},
		{"scalar map wildcard and quoted key", account, []string{"attributes.*"}, "attributes.`some.key`"},
		{"scalar map terminal wildcard", account, []string{"attributes.*"}, "attributes.*"},
		{"root wildcard", account, []string{"attributes.*"}, "*"},
		{"scalar map whole and concrete key", account, []string{"attributes"}, "attributes.some_key"},
		{"exact concrete key", account, []string{"attributes.someKey"}, "attributes.someKey"},
		{"map key case", account, []string{"attributes.some_key"}, "attributes.someKey"},
		{"noncanonical map key", account, []string{"attributes.someKey"}, "attributes.`someKey`"},
		{"exact quoted key", account, []string{"attributes.`some.Key`"}, "attributes.`some.Key`"},
		{"message map terminal wildcard", account, []string{"delegates.*"}, "delegates.*"},
		{"message map wildcard and concrete key", account, []string{"delegates.*"}, "delegates.someKey"},
		{"message map narrowed by wildcard descendant", account, []string{"delegates.*", "delegates.*.email"}, "delegates.k"},
		{"message map narrowed by concrete descendant", account, []string{"delegates.*", "delegates.admin.email"}, "delegates.admin"},
		{"message map with unrelated concrete descendant", account, []string{"delegates.*", "delegates.admin.email"}, "delegates.other"},
		{"message map narrowed wildcard expansion", account, []string{"delegates.*", "delegates.*.email"}, "delegates.*"},
		{"message map explicit leaf", account, []string{"delegates.*", "delegates.admin.email"}, "delegates.admin.email"},
		{"dynamic wildcard and concrete key", dynamic, []string{"extra_data.*"}, "extra_data.someKey"},
		{"dynamic terminal wildcard", dynamic, []string{"extra_data.*"}, "extra_data.*"},
		{"dynamic tail", dynamic, []string{"extra_data.someKey.innerKey"}, "extra_data.someKey.innerKey"},
		{"noncanonical dynamic key", dynamic, []string{"extra_data.someKey"}, "extra_data.`someKey`"},
		{"literal dynamic star", dynamic, []string{"extra_data.`*`"}, "extra_data.`*`"},
		{"list whole", dynamic, []string{"repeated_setting"}, "repeated_setting"},
		{"list wildcard", dynamic, []string{"repeated_setting"}, "repeated_setting.*"},
		{"list index", dynamic, []string{"repeated_setting"}, "repeated_setting.0"},
		{"list wildcard child", dynamic, []string{"repeated_setting"}, "repeated_setting.*.time_zone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := update.WithAllowedPaths(tc.allowed...)
			off, err := update.NewSpec(tc.resource, opts, update.WithJSONPathNames(false))
			require.NoError(t, err)
			on, err := update.NewSpec(tc.resource, opts, update.WithJSONPathNames(true))
			require.NoError(t, err)

			mask := maskOf([]string{tc.raw})
			want, wantErr := off.ResolveMask(tc.resource, mask)
			got, gotErr := on.ResolveMask(tc.resource, mask)
			require.Equal(t, wantErr, gotErr)
			require.Equal(t, want.Paths(), got.Paths())
		})
	}
}

func TestResolveMaskJSONPathNamesOverlap(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithAllowedPaths("general", "general.time_zone", "general.retention_days"))
	require.NoError(t, err)

	// All six orders of a parent and its child spelled both ways.
	for _, paths := range [][]string{
		{"general", "general.timeZone", "general.time_zone"},
		{"general", "general.time_zone", "general.timeZone"},
		{"general.timeZone", "general", "general.time_zone"},
		{"general.time_zone", "general", "general.timeZone"},
		{"general.timeZone", "general.time_zone", "general"},
		{"general.time_zone", "general.timeZone", "general"},
		{"general", "general.timeZone"},
		{"general.timeZone", "general"},
	} {
		t.Run(fmt.Sprint(paths), func(t *testing.T) {
			t.Parallel()

			resolved, err := spec.ResolveMask(resource, maskOf(paths))
			require.NoError(t, err)

			parent := slices.Index(paths, "general")
			child := slices.IndexFunc(paths, func(path string) bool { return path != "general" })
			require.Equal(t, []update.ResolvedPath{
				{Path: "general.time_zone", Index: child},
				{Path: "general.retention_days", Index: parent},
			}, resolved.Paths())
		})
	}
}

func TestJSONPathNamesValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, value string
		options     []update.Option
		behavior    annotations.FieldBehavior
		want        error
	}{
		{name: "required", behavior: annotations.FieldBehavior_REQUIRED, want: update.ErrBehaviorViolation},
		{name: "immutable", value: "new", options: []update.Option{update.WithImmutableFields("display_name")},
			behavior: annotations.FieldBehavior_IMMUTABLE, want: update.ErrProtectedField},
		{name: "identifier", value: "new", behavior: annotations.FieldBehavior_IDENTIFIER, want: update.ErrProtectedField,
			options: []update.Option{update.WithResolver(fieldbehavior.ResolverFunc(func(fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
				if fd.Name() == "display_name" {
					return []annotations.FieldBehavior{annotations.FieldBehavior_IDENTIFIER}
				}

				return nil
			}))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resource := &pb.Account{DisplayName: tc.value}
			current := &pb.Account{DisplayName: "old"}

			opts := append([]update.Option{update.WithJSONPathNames(true), update.WithAllowedPaths("display_name")}, tc.options...)
			spec, err := update.NewSpec(resource, opts...)
			require.NoError(t, err)

			mask := maskOf([]string{"displayName", "display_name"})
			resolved, err := spec.ResolveMask(resource, mask)
			require.NoError(t, err)

			violations, err := spec.ValidateResolved(resource, resolved, update.WithCurrent(current))
			require.NoError(t, err)
			require.Len(t, violations, 1)
			require.Equal(t, "display_name", violations[0].Path)
			require.Equal(t, tc.behavior, violations[0].Behavior)
			require.Zero(t, violations[0].Index)

			_, err = spec.Plan(resource, mask, update.WithCurrent(current))
			assertJSONPathError(t, err, tc.want, 0, "displayName")
		})
	}
}

func TestJSONPathNamesElementCount(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	current := proto.CloneOf(resource)
	field := resource.Descriptor().Fields().ByName("repeated_setting")
	input := resource.Mutable(field).List()
	input.Append(input.NewElement())

	stored := current.Mutable(field).List()
	stored.Append(stored.NewElement())
	stored.Append(stored.NewElement())

	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true))
	require.NoError(t, err)

	const raw = "repeatedSetting.*.timeZone"

	mask := maskOf([]string{"general.timeZone", raw})
	selection, err := spec.ResolveMask(resource, mask)
	require.NoError(t, err)

	_, err = spec.ValidateResolved(resource, selection, update.WithCurrent(current))
	assertJSONPathError(t, err, update.ErrElementCountMismatch, 1, raw)
	_, err = spec.Plan(resource, mask, update.WithCurrent(current))
	assertJSONPathError(t, err, update.ErrElementCountMismatch, 1, raw)
	path, _ := errors.AsType[*update.MaskPathError](err)
	require.ErrorContains(t, path.Err, fmt.Sprintf("%q", raw))

	// Standalone boundary errors name the canonical list whose count differs.
	_, err = update.Prepare(mask, proto.CloneOf(resource), update.WithCurrent(current))
	require.ErrorIs(t, err, update.ErrElementCountMismatch)
	require.ErrorContains(t, err, `"repeated_setting"`)

	request := proto.CloneOf(resource)
	pending, err := update.Prepare(mask, request)
	require.NoError(t, err)
	_, err = pending.Complete(current)
	require.ErrorIs(t, err, update.ErrElementCountMismatch)
	require.ErrorContains(t, err, `"repeated_setting"`)

	// The handler passes the sanitized mask. The Spec reports coordinates in
	// the original request even when the boundary drops its first field.
	rawMask := maskOf([]string{"serverNote", raw})
	err = provenanceRefusal(t, "Spec", resource, current, rawMask, []update.Option{jsonPathOutputOnly()},
		[]update.Option{update.WithJSONPathNames(true)})
	assertClientMaskError(t, err, "Spec", 1, raw, "repeated_setting", update.ErrElementCountMismatch)
	path, _ = errors.AsType[*update.MaskPathError](err)
	require.ErrorContains(t, path.Err, fmt.Sprintf("%q", raw))
}

func TestJSONPathNamesWriteNormalizer(t *testing.T) {
	t.Parallel()

	resource := &pb.Account{DisplayName: "new"}
	current := &pb.Account{DisplayName: "old"}
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithAllowedPaths("display_name"))
	require.NoError(t, err)

	patch := sourcePatch(spec, current, func(proto.Message, update.Plan) {})
	mask := maskOf([]string{"displayName"})
	normalizeErr := errors.New("invalid display name")
	_, err = patch.Run(t.Context(), resource, "", mask, update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
		require.Len(t, values, 1)
		require.Equal(t, "display_name", values[0].Path)

		return values[0].Path, normalizeErr
	}))
	require.ErrorIs(t, err, normalizeErr)
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.displayName", field.Field)
	assertJSONPathError(t, field.Err, normalizeErr, 0, "displayName")
}

func TestJSONPathNamesNormalizationCannotClearPresence(t *testing.T) {
	t.Parallel()

	resource := &pb.Account{DisplayName: "new"}
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true),
		update.WithResolver(fieldbehavior.ResolverFunc(func(protoreflect.FieldDescriptor) []annotations.FieldBehavior { return nil })))
	require.NoError(t, err)

	patch := sourcePatch(spec, &pb.Account{DisplayName: "old"}, func(proto.Message, update.Plan) {
		t.Error("invalid normalization reached Save")
	})
	_, err = patch.Run(t.Context(), resource, "", maskOf([]string{"displayName"}),
		update.WithWriteNormalizer(func(_ context.Context, values []update.WriteString) (string, error) {
			values[0].Value = ""
			return "", nil
		}))
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.displayName", field.Field)
	require.Equal(t, "normalization cannot clear field presence", field.Reason)

	if path, ok := errors.AsType[*update.MaskPathError](err); ok {
		require.NotNil(t, path.Err)
	}
}

func TestResolveMaskJSONPathNameCollisions(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	for _, tc := range []struct {
		raw, allowed string
	}{
		{"foo1", "foo_1"},
		{"aB", "a_b"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()

			spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithAllowedPaths(tc.allowed))
			require.NoError(t, err)
			_, err = spec.ResolveMask(resource, maskOf([]string{tc.raw}))
			assertJSONPathError(t, err, fieldmask.ErrInvalidPath, 0, tc.raw)

			spec, err = update.NewSpec(resource, update.WithJSONPathNames(true), update.WithAllowedPaths(tc.raw))
			require.NoError(t, err)
			resolved, err := spec.ResolveMask(resource, maskOf([]string{tc.raw}))
			require.NoError(t, err)
			require.Equal(t, []update.ResolvedPath{{Path: tc.raw, Index: 0}}, resolved.Paths())
		})
	}
}

func TestResolveMaskJSONPathCanonicalLength(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)

	const declared = "very_long_declared_name"

	// A short alias fits the wire limit but must also fit the canonical
	// result limit so downstream consumers receive bounded paths.
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithMaxPathLength(5))
	require.NoError(t, err)
	_, err = spec.ResolveMask(resource, maskOf([]string{"a"}))
	assertJSONPathError(t, err, fieldmask.ErrMaxPathLengthExceeded, 0, "a")
	path, _ := errors.AsType[*update.MaskPathError](err)
	require.Equal(t, declared, path.Field)

	spec, err = update.NewSpec(resource, update.WithJSONPathNames(true), update.WithMaxPathLength(len(declared)))
	require.NoError(t, err)
	resolved, err := spec.ResolveMask(resource, maskOf([]string{"a"}))
	require.NoError(t, err)
	require.Equal(t, []update.ResolvedPath{{Path: declared, Index: 0}}, resolved.Paths())
}

func TestResolveMaskJSONPathCollectionsAndRecursion(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true),
		update.WithAllowedPaths("next_resource.next_resource.general_settings.time_zone", "repeated_setting",
			"extra_data.someKey", "extra_data.`*`"))
	require.NoError(t, err)

	for _, tc := range []struct {
		raw, want, errorField string
	}{
		{raw: "nextResource.next_resource.generalSettings.timeZone", want: "next_resource.next_resource.general_settings.time_zone"},
		{raw: "repeatedSetting.0"},
		{raw: "repeatedSetting.*", errorField: "repeated_setting"},
		{raw: "repeatedSetting.*.timeZone", errorField: "repeated_setting.*.time_zone"},
		{raw: "extraData.`someKey`", errorField: "extra_data.someKey"},
		{raw: "extraData.`*`", want: "extra_data.`*`"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()

			resolved, err := spec.ResolveMask(resource, maskOf([]string{tc.raw}))
			if tc.want != "" {
				require.NoError(t, err)
				require.Equal(t, []update.ResolvedPath{{Path: tc.want, Index: 0}}, resolved.Paths())

				return
			}

			assertJSONPathError(t, err, fieldmask.ErrInvalidPath, 0, tc.raw)
			path, _ := errors.AsType[*update.MaskPathError](err)
			require.Equal(t, tc.errorField, path.Field)
		})
	}
}

func TestJSONPathNamesAnyTypeURL(t *testing.T) {
	t.Parallel()

	resource := &anypb.Any{}
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithAllowedPaths("type_url"))
	require.NoError(t, err)

	for _, raw := range []string{"type_url", "typeUrl"} {
		resolved, err := spec.ResolveMask(resource, maskOf([]string{raw}))
		if raw == "type_url" {
			require.NoError(t, err)
			require.Equal(t, []update.ResolvedPath{{Path: "type_url", Index: 0}}, resolved.Paths())
		} else {
			assertJSONPathError(t, err, fieldmask.ErrInvalidPath, 0, raw)
		}
	}

	_, err = spec.Plan(resource, maskOf([]string{"typeUrl"}))
	assertJSONPathError(t, err, fieldmask.ErrInvalidPath, 0, "typeUrl")
}

func TestJSONPathNamesOneofSwitch(t *testing.T) {
	t.Parallel()

	resource := &pb.Account{Billing: &pb.Account_InvoiceEmail{InvoiceEmail: "new@example.com"}}
	current := &pb.Account{Billing: &pb.Account_Card{Card: "stored"}}
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithImmutableFields("card"))
	require.NoError(t, err)

	mask := maskOf([]string{"invoiceEmail"})
	_, err = spec.Plan(resource, mask, update.WithCurrent(current))
	// The guard reports the protected member cleared by the switch.
	assertJSONPathError(t, err, update.ErrProtectedField, -1, "")
	path, _ := errors.AsType[*update.MaskPathError](err)
	require.Equal(t, "card", path.Field)

	plan, err := spec.Plan(resource, mask, update.WithCurrent(&pb.Account{}))
	require.NoError(t, err)
	require.Equal(t, []string{"invoice_email"}, plan.Paths)
}

func TestJSONPathNamesPatchChangedField(t *testing.T) {
	t.Parallel()

	resource := &pb.Account{DisplayName: "new"}
	spec, err := update.NewSpec(resource, update.WithJSONPathNames(true), update.WithImmutableFields("display_name"))
	require.NoError(t, err)

	patch := sourcePatch(spec, &pb.Account{DisplayName: "old"}, func(proto.Message, update.Plan) {
		t.Error("immutable field update reached Save")
	})
	_, err = patch.Run(t.Context(), resource, "", maskOf([]string{"display_name", "displayName"}))
	require.ErrorIs(t, err, update.ErrProtectedField)

	// First of the two spellings owns the duplicate.
	field, ok := errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.display_name", field.Field)
	assertJSONPathError(t, field.Err, update.ErrProtectedField, 0, "display_name")

	_, err = patch.Run(t.Context(), resource, "", maskOf([]string{"displayName", "display_name"}))
	field, ok = errors.AsType[*coreerrs.FieldError](err)
	require.True(t, ok)
	require.Equal(t, "resource.displayName", field.Field)
	assertJSONPathError(t, field.Err, update.ErrProtectedField, 0, "displayName")
}

func FuzzResolveMaskJSONPathNames(f *testing.F) {
	resource := jsonPathResource(f)
	options := []update.Option{jsonPathOutputOnly(), update.WithAllowedPaths(
		"general_settings", "general_settings.time_zone", "general_settings.retention_days",
		"label_values.*", "label_values.`a.b`", "extra_data.*", "extra_data.someKey",
		"extra_data.`*`", "foo_1", "a_b", "shared_a", "shared_b", "legacyCamel",
	)}
	on, err := update.NewSpec(resource, append(options, update.WithJSONPathNames(true))...)
	require.NoError(f, err)
	off, err := update.NewSpec(resource, options...)
	require.NoError(f, err)

	// Each row independently supplies its declared spelling and any alternate
	// input spellings. Invalid spellings are kept in the reference mask.
	variants := [][]string{
		{"general_settings", "generalSettings"},
		{"general_settings.time_zone", "generalSettings.timeZone", "generalSettings.time_zone", "general_settings.timeZone"},
		{"general_settings.retention_days", "generalSettings.retentionDays"},
		{"label_values.*", "labelValues.*"},
		{"label_values.`a.b`", "labelValues.`a.b`"},
		{"label_values.someKey", "labelValues.someKey"},
		{"extra_data.someKey", "extraData.someKey"},
		{"extra_data.`*`", "extraData.`*`"},
		{"extra_data.*", "extraData.*"},
		{"foo_1"},
		{"foo1"},
		{"a_b"},
		{"aB"},
		{"dup"},
		{"server_note", "serverNote"},
		{"*"},
		{"general_settings.`timeZone`"},
		{"legacy_camel"},
		{"extra_data.`someKey`", "extraData.`someKey`"},
		{"shared_a", "sharedA"},
		{"label_values.`someKey`", "labelValues.`someKey`"},
		{""},
	}
	for i := range variants {
		f.Add([]byte{byte(i), 1}, "")
	}

	f.Add([]byte{0, 1, 1, 2, 1, 0}, "")
	f.Add([]byte{1, 3, 14, 1}, "")
	f.Add([]byte{byte(len(variants)), 1}, "`a.b`")

	f.Fuzz(func(t *testing.T, selectors []byte, tail string) {
		var paths, declared []string

		for i := 0; i+1 < len(selectors); i += 2 {
			row := int(selectors[i]) % (len(variants) + 2)
			spelling := int(selectors[i+1])

			switch row {
			case len(variants), len(variants) + 1:
				field, jsonName := "label_values", "labelValues"
				if row == len(variants)+1 {
					field, jsonName = "extra_data", "extraData"
				}

				declared = append(declared, field+"."+tail)
				paths = append(paths, []string{field, jsonName}[spelling%2]+"."+tail)
			default:
				names := variants[row]
				declared = append(declared, names[0])
				paths = append(paths, names[spelling%len(names)])
			}
		}

		mask := maskOf(paths)
		got, err := on.ResolveMask(resource, mask)
		require.Equal(t, paths, mask.GetPaths())

		if err != nil {
			refusal, ok := errors.AsType[*update.MaskPathError](err)
			require.True(t, ok)
			require.NotNil(t, refusal.Err)

			if refusal.Index >= 0 {
				require.Less(t, refusal.Index, len(paths))
				assertJSONPathError(t, err, refusal.Err, refusal.Index, paths[refusal.Index])
			} else {
				require.True(t, errors.Is(err, fieldmask.ErrMaxPathsExceeded) || slices.Equal(paths, []string{"*"}),
					"refusal lost its index for %q: %v", paths, err)
				assertJSONPathError(t, err, refusal.Err, -1, "")
			}

			return
		}

		want, err := off.ResolveMask(resource, maskOf(declared))
		require.NoError(t, err, "accepted request %q", paths)
		require.Equal(t, want.Paths(), got.Paths())
	})
}

func TestPlanJSONPathNamesRejectsLegacyAliases(t *testing.T) {
	t.Parallel()

	resource := jsonPathResource(t)
	legacy, err := update.NewSpec(resource)
	require.NoError(t, err)
	exact, err := update.NewSpec(resource, update.WithJSONPathNames(true))
	require.NoError(t, err)

	for _, raw := range []string{"legacy_camel", "general.`timeZone`", "dup"} {
		mask := maskOf([]string{"general.timeZone", raw})
		_, err := legacy.Plan(resource, mask)
		require.NoError(t, err, "legacy spelling %q", raw)
		_, err = exact.Plan(resource, mask)
		assertJSONPathError(t, err, fieldmask.ErrInvalidPath, 1, raw)
	}
}
