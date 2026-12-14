// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package requestid_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/altessa-s/go-aip/requestid"
)

func TestDigest(t *testing.T) {
	t.Parallel()

	assert.Len(t, requestid.Digest(), requestid.DigestSize)
	assert.Equal(t, requestid.Digest("a", "b"), requestid.Digest("a", "b"))
	assert.NotEqual(t, requestid.Digest("ab", ""), requestid.Digest("a", "b"))
	assert.NotEqual(t, requestid.Digest("a", "b"), requestid.Digest("b", "a"))
	assert.NotEqual(t, requestid.Digest(""), requestid.Digest())

	empty := sha256.Sum256(nil)
	assert.Equal(t, hex.EncodeToString(empty[:]), hex.EncodeToString(requestid.Digest()))

	// The encoding is fixed: one field "x" is its length in eight big-endian bytes, then the byte.
	fixed := sha256.Sum256([]byte{0, 0, 0, 0, 0, 0, 0, 1, 'x'})
	assert.Equal(t, fixed[:], requestid.Digest("x"))
}
