// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package mongo_test

import (
	"testing"

	"github.com/altessa-s/go-mongox/bsonbound"

	"github.com/altessa-s/go-aip/filter/evaluator"
)

// go-mongox cannot import the evaluator, so it declares the budget rate and the document limit itself. The evaluator and the
// BSON encoder charge one budget, so a drift between the two copies skews the accounting without any error: this test is the guard.
func TestBSONBoundSharesTheEvaluatorBudgetContract(t *testing.T) {
	t.Parallel()

	if bsonbound.EncodedBytesPerUnit != evaluator.EncodedBytesPerUnit {
		t.Errorf("bsonbound.EncodedBytesPerUnit = %d, evaluator.EncodedBytesPerUnit = %d", bsonbound.EncodedBytesPerUnit, evaluator.EncodedBytesPerUnit)
	}

	if bsonbound.MaxDocumentBytes != evaluator.MaxDocumentBytes {
		t.Errorf("bsonbound.MaxDocumentBytes = %d, evaluator.MaxDocumentBytes = %d", bsonbound.MaxDocumentBytes, evaluator.MaxDocumentBytes)
	}

	var _ bsonbound.Budget = evaluator.Budget(nil)
}
