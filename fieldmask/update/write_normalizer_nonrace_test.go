// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

//go:build !race

package update_test

// noHookAllocationBudget is the allocation count of the test's Patch.Run
// path before the write normalizer was introduced.
const noHookAllocationBudget = 268
