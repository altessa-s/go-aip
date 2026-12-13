// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package requestid

import (
	"crypto/sha256"
	"encoding/binary"
)

// DigestSize is the length in bytes of a [Digest].
const DigestSize = sha256.Size

// Digest returns the SHA-256 of the significant fields of a request, each written as its length in eight big-endian bytes
// followed by its bytes, in the order given. The length prefixes keep two field lists apart even when their
// concatenations are equal, and the encoding does not depend on any serializer, so a server built from another version
// computes the same digest for the same values.
//
// A server that records a request ID in the transaction of the change, instead of keeping responses in a [Store], stores
// the digest with the key and compares a repeat's digest with it: equal digests replay the first outcome, different ones
// reject the repeat as [ErrRequestIDReused] does. The caller renders each field canonically, for example a timestamp in
// RFC 3339 UTC and a list in a fixed order, and leaves the request ID out.
func Digest(fields ...string) []byte {
	h := sha256.New()

	var size [8]byte

	for _, f := range fields {
		binary.BigEndian.PutUint64(size[:], uint64(len(f)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(f))
	}

	return h.Sum(nil)
}
