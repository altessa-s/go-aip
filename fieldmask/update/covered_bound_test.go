// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package update_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/altessa-s/go-aip/fieldmask/update"

	pb "github.com/altessa-s/go-aip/internal/proto/gen/fieldbehaviortest/v1"
)

// coveredDuplicates returns parent followed by n copies of child.
func coveredDuplicates(parent, child string, n int) []string {
	return append([]string{parent}, slices.Repeat([]string{child}, n)...)
}

// TestCoveredPathsBoundedAllocations uses distinct covered paths and a large
// unselected field. The complete merge effect is evaluated once, so copies of
// that unrelated payload cost a small multiple of its size per call, rather
// than per covered path. Duplicate paths alone would miss that regression.
//
// Not parallel: it reads the process-wide allocation counter, which parallel
// tests would disturb (parallel tests wait until the serial ones are done).
func TestCoveredPathsBoundedAllocations(t *testing.T) { //nolint:paralleltest // see above
	req := &pb.Account{Key: bytes.Repeat([]byte{1}, 1<<20), Delegates: map[string]*pb.Owner{}}
	paths := []string{"delegates"}

	for i := range 128 {
		key := fmt.Sprintf("k%d", i)
		req.Delegates[key] = &pb.Owner{Email: "e", Org: "o", Note: "n"}
		paths = append(paths, "delegates."+key+".org")
	}

	stored := proto.Clone(req)

	cloneBytes := allocatedBytes(func() { _ = proto.Clone(req) })
	// Keep the limit well below one copy per covered path.
	budget := 64 * cloneBytes
	opts := []update.Option{update.WithImmutableFields("delegates"), update.WithCurrent(stored)}

	var err error

	allocated := allocatedBytes(func() {
		_, err = update.ApplyMask(&fieldmaskpb.FieldMask{Paths: paths}, proto.Clone(req), opts...)
	})

	require.NoError(t, err)
	t.Logf("ApplyMask allocated %d bytes", allocated)
	require.Less(t, allocated, budget, "ApplyMask allocated %d bytes and an input clone allocated %d", allocated, cloneBytes)

	spec, err := update.NewSpec(&pb.Account{}, update.WithImmutableFields("delegates"))
	require.NoError(t, err)

	allocated = allocatedBytes(func() {
		_, err = spec.Plan(req, &fieldmaskpb.FieldMask{Paths: paths}, update.WithCurrent(stored))
	})

	require.NoError(t, err)
	t.Logf("Spec.Plan allocated %d bytes", allocated)
	require.Less(t, allocated, budget, "Spec.Plan allocated %d bytes and an input clone allocated %d", allocated, cloneBytes)
}

// TestCoveredPathsCheckedOnce pins the exact case of a collection named whole
// and its whole elements repeated, ["members", "members.*" x 999], over
// elements whose REQUIRED field is empty: each element is reported once.
func TestCoveredPathsCheckedOnce(t *testing.T) {
	t.Parallel()

	req := &pb.Account{Members: slices.Repeat([]*pb.Owner{{Org: "o"}}, 50)}
	_, err := update.ApplyMask(&fieldmaskpb.FieldMask{Paths: coveredDuplicates("members", "members.*", 999)}, req)
	require.Len(t, behaviorViolations(t, err), 50)
}

// Rejected updates additionally run the reference walk. Its sparse comparison
// holders still copy the selected protected subtree for each distinct covered
// selection, so the budget here scales with that payload and path count.
func TestRejectedCoveredPathsAllocations(t *testing.T) { //nolint:paralleltest // process-wide allocation counter
	const payloadBytes = 1 << 20

	original := &descriptorpb.FileDescriptorProto{Options: &descriptorpb.FileOptions{JavaPackage: new("new"),
		UninterpretedOption: []*descriptorpb.UninterpretedOption{{StringValue: bytes.Repeat([]byte{1}, payloadBytes)}}}}
	stored := proto.CloneOf(original)
	stored.Options.JavaPackage = new("old")
	options := []update.Option{update.WithAtomicMessage(nil), update.WithImmutableFields("options")}
	cloneBytes := allocatedBytes(func() { _ = proto.Clone(original.Options) })

	for _, covered := range []int{2, 12} {
		paths := []string{"options"}

		fields := original.Options.ProtoReflect().Descriptor().Fields()
		for i := range covered {
			paths = append(paths, "options."+string(fields.Get(i).Name()))
		}

		for _, entry := range []string{"ApplyMask", "Complete", "Spec"} {
			t.Run(fmt.Sprintf("%d/%s", covered, entry), func(t *testing.T) {
				req := proto.CloneOf(original)
				raw := maskOf(paths)
				spec, err := update.NewSpec(req, options...)
				require.NoError(t, err)

				var pending *update.DeferredPlan

				if entry == "Complete" {
					pending, err = update.Prepare(raw, req, options...)
					require.NoError(t, err)
				}

				allocated := allocatedBytes(func() {
					switch entry {
					case "ApplyMask":
						_, err = update.ApplyMask(raw, req, append(slices.Clone(options), update.WithCurrent(stored))...)
					case "Complete":
						_, err = pending.Complete(stored)
					case "Spec":
						_, err = spec.Plan(req, raw, update.WithCurrent(stored))
					}
				})

				requireProtectedRefusal(t, err, entry)

				t.Logf("%s with %d covered paths allocated %d bytes", entry, covered, allocated)
				require.Less(t, allocated, uint64(12+4*covered)*cloneBytes)
				requireProtoEqual(t, original, req)
				require.Equal(t, "old", stored.Options.GetJavaPackage())
			})
		}
	}
}
