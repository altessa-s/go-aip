// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

// Package update applies a field mask to an update request: AIP-134 update masks, AIP-203 field behaviors, AIP-154 etag
// preconditions and AIP-163 validate_only, on the masks of the fieldmask package.
//
// Apply, ValidateStrict and Spec.Plan apply the field behaviors of AIP-203 to an update mask: OUTPUT_ONLY paths are ignored at any
// depth, IMMUTABLE and IDENTIFIER values are compared with the stored resource passed with WithCurrent (unchanged ignored, changed
// rejected; retained for caller comparison without WithCurrent, outside the effective mask). REQUIRED paths must hold non-empty
// values, and a message named whole keeps its stored
// server-managed values. They and Patch keep the presence of the update mask (AIP-134), as fieldmask.FromProtoFieldMask builds it: nil
// is the implied mask of the populated fields, a provided empty mask is a no-op and "*" is a full
// replacement. An interim effective mask may be empty while validation or writes remain deferred: always complete a Prepare plan
// against stored state (directly or through Spec.Plan or Patch). Only a successfully completed empty mask or completed Plan.Empty means there
// are no writes. For explicit empty masks, stateless Apply, ValidateStrict and ApplyMask leave the message untouched.
// Prepare captures the original input, then clears OUTPUT_ONLY and filters unselected values even when no write paths remain,
// preserving routing identities and unverified protected input under the configured policy. Merge and MergePaths copy the fields
// of update paths in a read-modify-write, and Patch runs the whole read-modify-write with an optional
// AIP-154 etag precondition (Int64Precondition, TagPrecondition), allow_missing and AIP-163 validate_only.
// [WithWriteNormalizer] lets [Patch.Run] normalize eligible populated strings in the effective mask and [Plan.Secret] values
// after checking the original caller values. An allow_missing create ignores the mask and normalizes eligible populated
// strings throughout the planned resource after OUTPUT_ONLY clearing. Validate-only runs the same hook.
//
// ApplyMask applies the raw update_mask of a request as the client sent it, checks every path on its own (a path another one covers
// included, which a fieldmask.FieldMask cannot hold) and returns the effective mask to write back to the request.
//
// [Spec.ResolveMask] resolves the original mask for validators before any field value checks.
// [Spec.ValidateResolved] checks that scope on the original resource, including explicitly named leaves
// under inactive oneof branches and the element counts of covered collection paths. With [WithCurrent],
// an omitted mask also checks protected input outside the public scope, including protected fields
// inside excluded collections and atomic messages. Pass the original mask to [Spec.Plan] to preserve
// whole-message write intent, including clearing an absent message.
//
// [Spec.FieldPolicy] reads the effective policy of a descriptor route independently of the
// mask and allow-list. It also reports field behavior inside messages selected as a whole.
// Build routes from the exact descriptors of the spec's schema. NewSpec snapshots declared
// root-field policy, and the spec resolves other nested descriptors and extensions on demand.
//
// # Usage
//
//	effective, err := update.ApplyMask(req.GetUpdateMask(), req.GetUser(), update.WithCurrent(stored))
//	if err != nil {
//		return err
//	}
//	req.UpdateMask = effective.ToProtoFieldMask()
//
//	mask, err := fieldmask.FromProtoFieldMask(req.GetUpdateMask())
//	if err != nil {
//		return err
//	}
//	err = update.Apply(mask, req.GetUser(), update.WithCurrent(stored))
//
//	spec, err := update.NewSpec(&pb.User{}, update.WithImmutableFields("email"))
//	plan, err := spec.Plan(req.GetUser(), req.GetUpdateMask(), update.WithCurrent(stored))
//	err = update.MergePaths(merged, req.GetUser(), plan.Paths)
//
// See README.md for the complete guide, options and errors.
package update
