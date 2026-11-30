// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update

import (
	"math"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/altessa-s/go-aip/fieldmask"
)

// Serial because allocation counters are process-wide. Top-level parallel
// tests wait for serial tests to finish.
func TestWriteNormalizerUnsetAllocations(t *testing.T) { //nolint:paralleltest // process-wide allocation counter
	in := &descriptorpb.FileDescriptorProto{Package: new("example")}

	spec, err := NewSpec(in)
	if err != nil {
		t.Fatal(err)
	}

	merged := &descriptorpb.FileDescriptorProto{}

	plan, err := spec.Plan(in, &fieldmaskpb.FieldMask{Paths: []string{"package"}}, WithCurrent(merged))
	if err != nil {
		t.Fatal(err)
	}

	// These are the pre-normalizer merge operations, with the same plan,
	// message types, and policy as Patch.run passes to mergePlan.
	beforeHook := func() error {
		src, err := cloneMessage(in)
		if err != nil {
			return err
		}

		policy := *spec.opts
		policy.current = merged

		if err := clearOutputOnlyKeeping(src, fieldmask.FromPaths(plan.Paths...), &policy); err != nil {
			return err
		}

		return mergePaths(merged, src, plan.Paths, spec.opts)
	}

	patch := Patch[proto.Message, proto.Message, *int64]{Spec: spec}
	ctx := t.Context()
	options := newPatchOptions()
	withoutHook := func() error { return patch.mergePlan(ctx, merged, in, plan, nil, nil, options) }

	measure := func(merge func() error) float64 {
		best := math.Inf(1)
		// AllocsPerRun warms up each batch. Background goroutines can only
		// add allocations, so one quiet batch per path is enough to observe
		// its steady-state cost without tolerating a per-run regression.
		for range 5 {
			best = min(best, testing.AllocsPerRun(100, func() {
				merged.Reset()

				if err := merge(); err != nil {
					t.Fatal(err)
				}
			}))
		}

		if got := merged.GetPackage(); got != in.GetPackage() {
			t.Fatalf("merged package = %q, want %q", got, in.GetPackage())
		}

		return best
	}

	reference, unset := measure(beforeHook), measure(withoutHook)
	if unset != reference {
		t.Errorf("merge without normalizer allocated %g per run, pre-normalizer merge allocated %g", unset, reference)
	}
}
