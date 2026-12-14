// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package fieldmask

import (
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// UpdatePaths resolves the paths an AIP-134 update writes. A mask of "*" alone selects every path of mutable; an omitted
// (nil) mask selects the paths populated returns, which a server derives from the fields the request sets; any other
// mask, an empty one included, selects exactly its own paths, which the caller validates against mutable beforehand.
// The result is a new slice, empty and not nil for an empty mask; populated is called only for an omitted mask.
func UpdatePaths(mask *fieldmaskpb.FieldMask, mutable []string, populated func() []string) []string {
	switch paths := mask.GetPaths(); {
	case mask == nil:
		if populated == nil {
			return nil
		}

		return populated()
	case slices.Equal(paths, []string{"*"}):
		return slices.Clone(mutable)
	default:
		return append(make([]string, 0, len(paths)), paths...)
	}
}

// SetPaths returns the populated function of [UpdatePaths] for a resource: it lists the paths of mutable whose field msg
// sets, in the order of mutable. A path may name a nested field ("profile.about"); it counts as set when every message
// along it is set and its last field is set. A field without presence is set when it holds a non-zero value, a
// repeated field or a map when it is not empty. A path that names no field of msg is left out.
func SetPaths(msg proto.Message, mutable []string) func() []string {
	return func() []string {
		if msg == nil {
			return nil
		}

		m := msg.ProtoReflect()

		return slices.DeleteFunc(slices.Clone(mutable), func(path string) bool { return !pathSet(m, path) })
	}
}

// pathSet reports whether the dotted path of field names is set in m.
func pathSet(m protoreflect.Message, path string) bool {
	if !m.IsValid() {
		return false
	}

	head, rest, nested := strings.Cut(path, ".")

	fd := m.Descriptor().Fields().ByName(protoreflect.Name(head))
	if fd == nil || !m.Has(fd) {
		return false
	}

	if !nested {
		return true
	}

	if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
		return false
	}

	return pathSet(m.Get(fd).Message(), rest)
}
