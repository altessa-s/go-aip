// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update

//go:generate optgen generate --type=options --option-type=Option --output=options_gen.go

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/altessa-s/go-atlas-core/types/nilcheck"

	"github.com/altessa-s/go-aip/fieldbehavior"
	"github.com/altessa-s/go-aip/fieldmask"
	"github.com/altessa-s/go-aip/internal/behavior"
	"github.com/altessa-s/go-aip/internal/maskpath"
)

// options configures update planning and path traversal: the mask policy
// [NewSpec] captures and the merge, synthesis and path helpers share, and the
// per-request values of [Apply], [ValidateStrict] and [Spec.Plan].
type options struct {
	// WithResolver replaces annotation lookup for update planning, including nested fields. Nil uses annotations.
	resolver          fieldbehavior.Resolver `optgen:"default=fieldbehavior.AnnotationResolver{}"`
	identityFields    []string               `optgen:"default=[]string{fieldID, fieldEtag},allownull"`
	impliedSkipFields []string               `optgen:"allownull"`
	immutableFields   []string               `optgen:"allownull"`
	// WithAllowedPaths restricts [Spec.ResolveMask] when configured in [NewSpec].
	// The constructor resolves aliases in the list to declared protobuf names.
	// Explicit request paths must match a compiled entry exactly, using the same
	// declared names and key quoting as [ResolvedMask.Paths]. Backticks quote empty
	// keys, keys containing a dot or backtick, and literal JSON "*" keys. Double
	// embedded backticks. Include trailing wildcards when the entry specifies them.
	// [WithJSONPathNames] also permits exact JSON field names. Each map key
	// must match the compiled entry, including a wildcard where specified.
	// Other spellings return a [*MaskPathError] wrapping [fieldmask.ErrInvalidPath].
	// Passing no paths permits none. List entries must name the whole list.
	// A listed message expands to its eligible subtree unless descendant entries
	// narrow the selection. Pass the original mask to the write planner.
	allowedPaths []string `optgen:"allownull"`
	// WithJSONPathNames lets a Spec accept an unquoted field segment by its
	// exact protobuf JSONName as well as by its declared name. The declared
	// name wins on a collision, and a JSON name shared by multiple fields is
	// ambiguous. A path can mix both spellings. For google.protobuf.Any fields,
	// use declared names such as type_url. Configure this option in [NewSpec].
	// It defaults to false.
	// ResolveMask, Plan and Patch use this spelling policy for explicit paths.
	// Map keys, wildcards and dynamic tails retain their original interpretation.
	//
	// [AIP-161] says "Field masks must always be relative to the resource".
	// The [FieldMask JSON encoding] says field names are "converted to/from
	// lower-camel naming conventions". This option matches descriptor names
	// in paths already supplied to the Spec, including explicit json_name.
	//
	// [AIP-161]: https://google.aip.dev/161
	// [FieldMask JSON encoding]: https://protobuf.dev/reference/protobuf/google.protobuf/#field-mask
	jsonPathNames       bool                                      `optval:"param"`
	atomicMessage       func(protoreflect.MessageDescriptor) bool `optgen:"default=DefaultAtomicMessage"`
	updateMaskFieldName string                                    `optgen:"default=DefaultUpdateMaskField"`
	// WithStrictDynamicPaths limits the paths into google.protobuf.Struct, Value and ListValue fields to the
	// AIP-161 rule: a Struct field whole, "*" or one key, and nothing deeper; a Value or ListValue whole only. By
	// default a path walks the dynamic JSON below a Struct key (an extension beyond AIP-161, see the path grammar).
	// Strict deep paths are rejected in every PathValidationMode.
	strictDynamicPaths bool `optval:"param"`
	// WithMaxPathDepth bounds the segments of a path ("*" and quoted keys included). Zero is unlimited; a negative
	// value keeps the default.
	maxPathDepth int `optgen:"default=fieldmask.DefaultMaxPathDepth" optval:"positive=allow_zero"`
	// WithMaxPaths bounds the paths of a mask. Zero is unlimited; a negative value keeps the default.
	maxPaths int `optgen:"default=fieldmask.DefaultMaxPaths" optval:"positive=allow_zero"`
	// WithMaxPathLength bounds path lengths in bytes. Update planning also checks
	// the canonical paths it produces so they fit the same limit. Zero is
	// unlimited; a negative value keeps the default.
	maxPathLength int `optgen:"default=fieldmask.DefaultMaxPathLength" optval:"positive=allow_zero"`

	// current is the stored resource the update applies to, a message of the
	// request resource's type. With it an IMMUTABLE or IDENTIFIER value equal
	// to the stored one is ignored and a different one is a violation
	// (AIP-203); without it (nil) protected values are kept for the caller
	// to compare and excluded from the effective write mask.
	current proto.Message `optgen:"allownull"`

	// WithDeferredPlan supplies the plan made by [Prepare] to [Spec.Plan]. It must belong to the same resource instance.
	deferredPlan *DeferredPlan `optgen:"allownull"`
	// WithPlanContext lets [Spec.Plan] find the resource's plan attached by [ContextWithPlan]. [Patch.Run] supplies its context automatically.
	planContext context.Context `optgen:"allownull"`

	pathValidation PathValidationMode
	pathReporter   func(*fieldmask.ValidationError) `opt:"PathValidationReporter"`

	// WithStrict makes [ApplyMask] check the mask as [ValidateStrict] does: every path is enforced whatever [WithPathValidation]
	// says, and every refusal is a *[StrictError] matching [ErrInvalidUpdateMask]. ApplyMask and Prepare read it.
	strict bool `optval:"param"`
}

// behaviors returns the annotations of fd. The default resolver's cached
// slice is returned without a copy: callers must not modify the result.
func (o *options) behaviors(fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
	return resolveBehaviors(o.resolver, fd)
}

func resolveBehaviors(resolver fieldbehavior.Resolver, fd protoreflect.FieldDescriptor) []annotations.FieldBehavior {
	if nilcheck.IsNil(resolver) {
		return behavior.Shared(fd)
	}

	if _, standard := resolver.(fieldbehavior.AnnotationResolver); standard {
		return behavior.Shared(fd)
	}

	return resolver.Resolve(fd)
}

func (o *options) serverManaged(fd protoreflect.FieldDescriptor) annotations.FieldBehavior {
	return o.classifyField(fd, false).managedBehavior()
}

func (o *options) expandable(fd protoreflect.FieldDescriptor) bool {
	return isExpandableMessage(fd) && (o.atomicMessage == nil || !o.atomicMessage(fd.Message()))
}

// checkAtomicMask prevents a partial mutation from descending into an atomic value.
func (o *options) checkAtomicMask(msk fieldmask.FieldMask, md protoreflect.MessageDescriptor, prefix string) error {
	for name, nested := range msk {
		if nested == nil {
			continue
		}

		fd := md.Fields().ByName(protoreflect.Name(name))
		if fd == nil {
			continue
		}

		child := fd.Message()
		if fd.IsMap() {
			child = fd.MapValue().Message()
		}

		if child == nil {
			continue
		}

		path := behavior.JoinPath(prefix, name)
		atomic := o.atomicMessage != nil && o.atomicMessage(child)

		if fd.IsList() || fd.IsMap() {
			// The sub-mask of a collection is keyed by element: a key or "*"
			// naming an element whole replaces it, an atomic value included;
			// only a path into an element descends into its message.
			for key, sub := range elementMasks(fd, nested) {
				switch {
				case atomic:
					return &fieldmask.ValidationError{Path: elementPath(path, key), Reason: reasonAtomicWhole}
				case maskpath.IsDynamicMessage(child):
				default:
					if err := o.checkAtomicMask(sub, child, elementPath(path, key)); err != nil {
						return err
					}
				}
			}

			continue
		}

		switch {
		case atomic:
			return &fieldmask.ValidationError{Path: path, Reason: reasonAtomicWhole}
		case maskpath.IsDynamicMessage(child):
			continue // dynamic JSON: keys, not fields
		}

		if err := o.checkAtomicMask(nested, child, path); err != nil {
			return err
		}
	}

	return nil
}

// reasonAtomicWhole is the reason of a path into an atomic message.
const reasonAtomicWhole = "atomic message must be selected as a whole"

// rejectAtomicDescent returns the *fieldmask.ValidationError of raw, a path
// the schema rejects, when its fields walk into a message the atomic policy
// keeps whole ([WithAtomicMessage]) and more segments follow, whatever they
// are ("delete_time.typo", "deleteTime.*"): such a path is refused in every
// [PathValidationMode], as [options.checkAtomicMask] refuses a valid one,
// rather than dropped. It returns nil for any other path.
func (o *options) rejectAtomicDescent(md protoreflect.MessageDescriptor, raw string) error {
	segs, err := maskpath.Parse(raw)
	if err != nil || o.atomicMessage == nil {
		return nil
	}

	lookup := maskpath.Check{Aliases: true}
	out := make([]string, 0, len(segs))

	for i := 0; i < len(segs)-1; i++ {
		if maskpath.IsDynamicMessage(md) || maskpath.IsWildcard(segs[i]) {
			return nil
		}

		fd := lookup.Lookup(md, segs[i].Text)
		if fd == nil {
			return nil
		}

		out = append(out, string(fd.Name()))
		child := fd.Message()

		if fd.IsList() || fd.IsMap() {
			i++ // the element key or "*"
			if i == len(segs)-1 {
				return nil
			}

			out = append(out, segs[i].Text)
			child = maskpath.ValueMessage(fd)
		}

		switch {
		case child == nil:
			return nil
		case o.atomicMessage(child):
			return &fieldmask.ValidationError{Path: maskpath.Join(out), Reason: reasonAtomicWhole}
		}

		md = child
	}

	return nil
}

// limits returns the mask limits of o.
func (o *options) limits() maskpath.Limits {
	return maskpath.Limits{MaxPaths: o.maxPaths, MaxPathLength: o.maxPathLength, MaxPathDepth: o.maxPathDepth}
}

// validateMaskLimits reports the first limit paths break as a
// *fieldmask.ValidationError (no path for the path count), or nil.
func (o *options) validateMaskLimits(paths []string) error {
	if v := o.limits().CheckMask(paths); v != nil {
		return &fieldmask.ValidationError{Path: v.Path, Reason: v.Reason, Cause: v.Cause}
	}

	return nil
}

// limitFieldError is the limit violation v as the field error of
// [Spec.Plan]: on the offending path, or on the bare mask field for the path
// count.
func limitFieldError(v *maskpath.Violation) error {
	return indexedFieldError(v.Cause, v.Index, v.Path, "", v.Reason)
}

// validationError returns err, an error of the path grammar, as the
// *fieldmask.ValidationError of the path it names; any other error as it is.
func validationError(err error) error {
	if e, ok := errors.AsType[*maskpath.Error](err); ok {
		return &fieldmask.ValidationError{Path: e.Path, Reason: e.Reason}
	}

	return err
}
