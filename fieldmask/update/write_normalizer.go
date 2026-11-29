// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update

import (
	"context"
	"maps"
	"slices"
	"strconv"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/altessa-s/go-aip/fieldmask"
	"github.com/altessa-s/go-aip/internal/behavior"
	"github.com/altessa-s/go-aip/internal/maskpath"
	"github.com/altessa-s/go-aip/internal/maskwalk"

	coreerrs "github.com/altessa-s/go-atlas-core/errors"
)

// WriteString is a populated string selected for writing by [Patch.Run].
// A [WithWriteNormalizer] callback may replace Value. Path and Descriptor
// describe the original field and any changes to them are ignored. Entries
// must stay in order, and the callback must finish all edits before returning.
// Validation is not rerun after normalization, so edits must be limited to
// format canonicalization that preserves validity. REQUIRED singular strings
// and singular strings with implicit presence must remain non-empty.
//
// Only protobuf string fields, including string list elements and map values,
// are exposed. Well-known types such as google.protobuf.StringValue, Any,
// FieldMask, Struct, Value, ListValue, Timestamp and Duration are opaque.
// Custom atomic messages are selected whole and may contribute string fields.
type WriteString struct {
	// Path uses resource-relative proto names, with concrete list indices
	// and quoted map keys where needed.
	Path string
	// Descriptor is the declared field, including for a list or map value.
	Descriptor protoreflect.FieldDescriptor
	// Value is the string to write.
	Value string
}

type writeNormalization struct {
	spec     *Spec
	pending  *DeferredPlan
	creating bool
	values   []WriteString
	targets  []writeTarget
}

type writeTarget struct {
	path     string
	required bool
	implicit bool
	set      func(protoreflect.Value)
}

func (n *writeNormalization) apply(ctx context.Context, field string, o *patchOptions) error {
	if len(n.values) == 0 {
		return nil
	}

	if path, err := o.writeNormalizer(ctx, n.values); err != nil {
		if path != "" {
			field = behavior.JoinPath(field, path)
		}

		return &coreerrs.FieldError{Field: field, Reason: "cannot normalize value", Err: err}
	}

	for i, target := range n.targets {
		value := n.values[i].Value
		if value == "" && target.required {
			return &coreerrs.FieldError{Field: behavior.JoinPath(field, target.path), Reason: behavior.ReasonRequired, Err: ErrBehaviorViolation}
		}

		if value == "" && target.implicit {
			return &coreerrs.FieldError{Field: behavior.JoinPath(field, target.path), Reason: "normalization cannot clear field presence"}
		}

		target.set(protoreflect.ValueOfString(value))
	}

	return nil
}

func (n *writeNormalization) add(fd protoreflect.FieldDescriptor, path, value string, root bool, set func(protoreflect.Value)) {
	target := writeTarget{path: path, set: set}
	if !fd.IsMap() && !fd.IsList() {
		target.implicit = !fd.HasPresence()
		target.required = n.classification(fd, root).required ||
			(n.pending != nil && n.pending.policy.classifyField(fd, root).required)
	}

	n.values = append(n.values, WriteString{Path: path, Descriptor: fd, Value: value})
	n.targets = append(n.targets, target)
}

// collectSecrets uses the captured values read by Plan.Secret. Unset secrets
// named for clearing have no captured string.
func (n *writeNormalization) collectSecrets(secrets map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		fd := n.spec.desc.Fields().ByName(protoreflect.Name(name))
		if !n.protected(fd, true) {
			n.add(fd, name, secrets[name], true, func(v protoreflect.Value) { secrets[name] = v.String() })
		}
	}
}

func (n *writeNormalization) collect(m protoreflect.Message, selection fieldmask.FieldMask, prefix string) {
	if !m.IsValid() || opaqueWriteMessage(m.Descriptor()) {
		return
	}

	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		name := string(fd.Name())

		sub, selected := selection[name]
		if (selection != nil && !selected) || !m.Has(fd) || n.protected(fd, prefix == "") {
			continue
		}

		path := behavior.JoinPath(prefix, name)

		switch {
		case fd.IsMap():
			n.collectMap(m.Mutable(fd).Map(), fd, sub, path)
		case fd.IsList():
			n.collectList(m.Mutable(fd).List(), fd, sub, path)
		case fd.Message() != nil:
			n.collect(m.Mutable(fd).Message(), sub, path)
		case fd.Kind() == protoreflect.StringKind:
			n.add(fd, path, m.Get(fd).String(), prefix == "", func(v protoreflect.Value) { m.Set(fd, v) })
		}
	}
}

// opaqueWriteMessage keeps protocol values out of the domain string hook.
func opaqueWriteMessage(md protoreflect.MessageDescriptor) bool {
	switch md.FullName() {
	case "google.protobuf.Any", "google.protobuf.FieldMask", "google.protobuf.Timestamp", "google.protobuf.Duration",
		"google.protobuf.StringValue", "google.protobuf.BytesValue", "google.protobuf.BoolValue",
		"google.protobuf.DoubleValue", "google.protobuf.FloatValue", "google.protobuf.Int32Value",
		"google.protobuf.Int64Value", "google.protobuf.UInt32Value", "google.protobuf.UInt64Value":
		return true
	default:
		return maskpath.IsDynamicMessage(md)
	}
}

func (n *writeNormalization) protected(fd protoreflect.FieldDescriptor, root bool) bool {
	if n.creating {
		return false
	}

	if n.pending != nil && n.pending.policy.classifyField(fd, root).managedBehavior() != annotations.FieldBehavior_FIELD_BEHAVIOR_UNSPECIFIED {
		return true
	}

	return n.classification(fd, root).managedBehavior() != annotations.FieldBehavior_FIELD_BEHAVIOR_UNSPECIFIED
}

func (n *writeNormalization) classification(fd protoreflect.FieldDescriptor, root bool) fieldClassification {
	if root {
		return n.spec.rootClassification(fd)
	}

	return n.spec.opts.classifyField(fd, false)
}

func (n *writeNormalization) collectList(list protoreflect.List, fd protoreflect.FieldDescriptor, sub fieldmask.FieldMask, path string) {
	if sub != nil {
		sub = sub[maskpath.Wildcard]
		if len(sub) == 0 {
			return
		}
	}

	for i := range list.Len() {
		value := list.Get(i)
		itemPath := behavior.JoinPath(path, strconv.Itoa(i))

		switch {
		case fd.Message() != nil:
			n.collect(value.Message(), sub, itemPath)
		case fd.Kind() == protoreflect.StringKind:
			n.add(fd, itemPath, value.String(), false, func(v protoreflect.Value) { list.Set(i, v) })
		}
	}
}

func (n *writeNormalization) collectMap(mm protoreflect.Map, fd protoreflect.FieldDescriptor, sub fieldmask.FieldMask, path string) {
	for _, key := range behavior.SortedMapKeys(mm) {
		var nested fieldmask.FieldMask

		if sub != nil {
			var named bool

			nested, named = maskwalk.KeyMask(sub, key.String())
			if !named {
				nested = sub[maskpath.Wildcard]
				if nested == nil {
					continue
				}
			}
		}

		itemPath := behavior.JoinPath(path, behavior.QuoteSegment(key.String()))

		switch {
		case fd.MapValue().Message() != nil:
			n.collect(mm.Mutable(key).Message(), nested, itemPath)
		case fd.MapValue().Kind() == protoreflect.StringKind && nested == nil:
			n.add(fd, itemPath, mm.Get(key).String(), false, func(v protoreflect.Value) { mm.Set(key, v) })
		}
	}
}
