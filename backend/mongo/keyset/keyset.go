// Copyright 2021-2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package keyset

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/altessa-s/go-atlas-core/types/nilcheck"
	"github.com/altessa-s/go-mongox/bsonfilter"
	"github.com/altessa-s/go-mongox/bsonraw"

	"github.com/altessa-s/go-aip/pagination/pagetoken"
)

const closeTimeout = 5 * time.Second

// idField is the document identity: the default tie-breaker, returned by an inclusion projection unless excluded.
const idField = "_id"

const (
	// DefaultPageSize is the page size [FindPage] uses when the query
	// limit is not positive.
	DefaultPageSize = 100
	// MaxPageSize caps the page size [FindPage] reads.
	MaxPageSize = 10_000
)

var (
	// ErrSort is returned by [FindPage] for a sort it cannot page: a
	// direction other than 1 or -1, an empty or repeated field, a field
	// starting with "$" or holding a NUL byte.
	ErrSort = errors.New("keyset: invalid sort")
	// ErrMissingKey is returned by [FindPage] when a returned document
	// lacks a sort field, holds null or an array there, or holds a date not
	// aligned to the timestamp precision — keyset paging needs a comparable
	// scalar in every sort field of every document.
	ErrMissingKey = errors.New("keyset: document lacks a sort value")
	// ErrProjection is returned by [FindPage] for a projection that
	// computes a sort field or a field containing one, or that leaves a
	// sort field out of the returned documents: the page position is read
	// from the returned document and must be the stored value. An exclusion
	// must not name a sort field or a field containing one, and an inclusion
	// must name every sort field or a field containing it ("_id" is
	// included unless excluded).
	ErrProjection = errors.New("keyset: projection drops or rewrites a sort field")
	// ErrPrecision is returned by [FindPage] for a TimestampPrecision that
	// is negative, below a millisecond or not a whole number of milliseconds.
	ErrPrecision = errors.New("keyset: invalid timestamp precision")
	// ErrTokensRequired is returned by [FindPage] for a query with a
	// page token but no codec. It wraps [pagetoken.ErrCodecRequired], so
	// [pagetoken.Classify] reports it as a malformed token.
	ErrTokensRequired = fmt.Errorf("keyset: %w", pagetoken.ErrCodecRequired)
)

// operationError keeps tokens, filter values and server diagnostics out of the message.
type operationError struct {
	operation string
	cause     error
}

func (e operationError) Error() string { return e.operation }
func (e operationError) Unwrap() error { return e.cause }

// DecodeError is the failure of decoding a returned document into the page type, whatever error the decoding returned: a
// driver decode error or the plain error of a type's own UnmarshalBSON. Err is that error.
type DecodeError struct {
	Err error
}

// Error identifies the failed operation.
func (e *DecodeError) Error() string { return "keyset: decode page document" }

// Unwrap returns the decoding error.
func (e *DecodeError) Unwrap() error { return e.Err }

// Query describes one page of a [FindPage] read.
type Query struct {
	// TimestampPrecision requires stored cursor dates to align to this resolution.
	// Zero uses BSON milliseconds. It is included in token bindings.
	TimestampPrecision time.Duration

	// Filter is the query predicate; nil matches every document. It is marshaled once, with Registry and BSONOptions: the page
	// token is bound to those bytes and the same bytes are sent to the server. A bson.M or map[string]any of several entries, at
	// any depth, is encoded as a bson.D of its entries in key order, since the driver encodes a map in an iteration order that
	// varies between runs: the same filter always binds the same token. A bson.D keeps its order, so an embedded-document literal,
	// which MongoDB compares in order, is a bson.D. It holds only the values [bsonfilter.Validate] admits.
	Filter bson.D
	// Registry encodes Filter; nil uses the driver's default registry. Pass the registry of the collection's client, database or
	// collection: the collection's own registry is not used, since the driver does not expose it.
	Registry *bson.Registry
	// BSONOptions are the encoder settings of the collection (options.Collection().SetBSONOptions); nil uses the defaults.
	BSONOptions *options.BSONOptions
	// Sort is the order, as the MongoDB order translator produces it: field names with 1 (ascending) or -1
	// (descending). TiebreakPath ascending is appended when absent; an empty
	// TiebreakPath selects "_id".
	Sort bson.D
	// TiebreakPath is the unique final sort path; empty uses "_id".
	TiebreakPath string
	// Projection limits the returned fields; it must keep the sort fields. It is encoded once with Registry and BSONOptions, the
	// check reads the selectors of the encoded document, and the driver executes those bytes.
	Projection bson.D
	// Limit is the page size: DefaultPageSize when not positive, at
	// most MaxPageSize.
	Limit int64
	// After is the token of the page to read; empty reads the first page.
	After string
	// Subject is the principal the token is bound to.
	Subject string
}

// Page is one page of a [FindPage] read.
type Page[T any] struct {
	// Items are the documents of the page in sort order.
	Items []T
	// Next is the token of the following page, empty on the last page.
	Next string
}

// executedFilter supplies the checked bytes directly to the driver, including
// when the collection registers its own codecs for bson.Raw or bson.D.
type executedFilter bson.Raw

func (f executedFilter) MarshalBSON() ([]byte, error) { return f, nil }

// sortKey is one sort key of a keyset read.
type sortKey struct {
	field string
	desc  bool
}

// FindPage reads one page of coll with a plain find, positioned by a signed
// page token rather than an offset. It works with any "_id" type (ObjectID,
// string, UUID) and streams documents instead of collecting them into one
// aggregation result, so the 16 MB document limit does not apply to a page.
//
// The token carries the sort values of the last document of a page and is
// bound with codec to the filter, the sort and the subject: replaying it
// under another filter, sort or principal fails with the [pagetoken] errors. A
// nil codec reads a single page and issues no Next token; a page token then
// fails with [ErrTokensRequired]. Every document must hold a comparable
// scalar of one BSON type in each sort field (see [ErrMissingKey]): a document
// with a null or missing sort value is not skipped, but a page that has to issue a
// continuation from it fails; a last page or a read without a codec issues none. A projection that drops a sort field fails with [ErrProjection] before
// the query. An index on the sort fields keeps each page a range scan. Continuation is
// keyset-based, not a snapshot: documents inserted ahead of the position
// appear on later pages. Documents are decoded with the collection's
// registry; a document that does not decode fails with a [DecodeError].
// The caller context owns the query deadline; FindPage adds no timeout.
func FindPage[T any](ctx context.Context, coll *mongo.Collection, codec pagetoken.Signer, q Query) (Page[T], error) {
	if nilcheck.IsNil(codec) {
		codec = nil
	}

	if q.TimestampPrecision == 0 {
		q.TimestampPrecision = time.Millisecond
	}

	if q.TimestampPrecision < time.Millisecond || q.TimestampPrecision%time.Millisecond != 0 {
		return Page[T]{}, ErrPrecision
	}

	keys, err := sortKeys(q.Sort, q.TiebreakPath)
	if err != nil {
		return Page[T]{}, err
	}

	projection, err := encodeProjection(q.Projection, q.Registry, q.BSONOptions)
	if err != nil {
		return Page[T]{}, err
	}

	if err = checkProjection(projection.selectors, keys); err != nil {
		return Page[T]{}, err
	}

	filter, err := bsonfilter.Prepare(ctx, q.Filter, q.Registry, q.BSONOptions)
	if err != nil {
		return Page[T]{}, err
	}

	bindings := newBindings(filter, keys, q.Subject+"/precision="+q.TimestampPrecision.String())

	predicate := executedFilter(filter)

	if q.After != "" {
		if codec == nil {
			return Page[T]{}, ErrTokensRequired
		}

		payload, resolveErr := codec.Resolve(q.After, bindings)
		if resolveErr != nil {
			return Page[T]{}, operationError{"keyset: decode page token", resolveErr}
		}

		values, decodeErr := decodePosition(payload, len(keys))
		if decodeErr != nil {
			return Page[T]{}, decodeErr
		}

		raw, marshalErr := bson.Marshal(withSeek(filter, keys, values))
		if marshalErr != nil {
			return Page[T]{}, operationError{"keyset: encode seek predicate", marshalErr}
		}

		predicate = executedFilter(raw)
	}

	limit := int64(pagetoken.PageSize(q.Limit, DefaultPageSize, MaxPageSize))

	sort := make(bson.D, 0, len(keys))
	for _, k := range keys {
		sort = append(sort, bson.E{Key: k.field, Value: sortDirection(k.desc)})
	}
	// The batch size lets the first batch hold the whole page plus the look-ahead document, so a page beyond the server's default
	// first batch (101) needs no getMore; the server also caps a batch by bytes, so the look-ahead can still arrive in a getMore.
	// The sort goes to the driver as bytes encoded here, so a collection registry that reorders bson.D keys cannot change the
	// order the seek predicate is built for.
	sortRaw, err := bson.Marshal(sort)
	if err != nil {
		return Page[T]{}, operationError{"keyset: encode sort", err}
	}

	opts := options.Find().SetSort(executedFilter(sortRaw)).SetLimit(limit + 1).SetBatchSize(int32(limit + 1)) //nolint:gosec // limit <= MaxPageSize

	if projection.raw != nil {
		// The checked bytes are the executed bytes: the check read the selectors the registry and options produced.
		opts.SetProjection(executedFilter(projection.raw))
	}

	cur, err := coll.Find(ctx, predicate, opts)
	if err != nil {
		return Page[T]{}, operationError{"keyset: find page", err}
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer closeCancel()

		_ = cur.Close(closeCtx)
	}() //nolint:errcheck // read-only cursor

	page := Page[T]{}

	last, more, err := readPage(ctx, cur, limit, &page.Items)
	if err != nil {
		return Page[T]{}, err
	}

	if !more || codec == nil {
		return page, nil
	}

	payload, err := encodePosition(last, keys, q.TimestampPrecision)
	if err != nil {
		return Page[T]{}, err
	}

	if page.Next, err = codec.Issue(payload, bindings); err != nil {
		return Page[T]{}, operationError{"keyset: encode page token", err}
	}

	return page, nil
}

// readPage decodes up to limit documents of cur into items and reports whether one more follows. It returns an owned copy of
// the last document of the page, which the position of the next page is read from.
func readPage[T any](ctx context.Context, cur *mongo.Cursor, limit int64, items *[]T) (last bson.Raw, more bool, err error) {
	*items = make([]T, 0, min(limit, DefaultPageSize))

	for cur.Next(ctx) {
		if int64(len(*items)) == limit {
			return last, true, nil
		}

		var item T
		if err = cur.Decode(&item); err != nil {
			return nil, false, &DecodeError{Err: err}
		}

		*items = append(*items, item)

		if int64(len(*items)) == limit {
			// The driver reuses the buffer behind Current on the next advance, which reads the look-ahead document.
			last = bytes.Clone(cur.Current)
		}
	}

	if err = cur.Err(); err != nil {
		return nil, false, operationError{"keyset: read page", err}
	}

	return last, false, nil
}

// sortKeys validates sort and ends it on the configured unique identity,
// appending that identity ascending when absent.
func sortKeys(sort bson.D, tiebreakPath string) ([]sortKey, error) {
	if tiebreakPath == "" {
		tiebreakPath = idField
	}

	if strings.HasPrefix(tiebreakPath, "$") || strings.Contains(tiebreakPath, "\x00") {
		return nil, fmt.Errorf("%w: tie-breaker path %q", ErrSort, tiebreakPath)
	}

	keys := make([]sortKey, 0, len(sort)+1)

	seen := make(map[string]struct{}, len(sort))
	for _, e := range sort {
		if e.Key == "" || strings.HasPrefix(e.Key, "$") || strings.Contains(e.Key, "\x00") {
			return nil, fmt.Errorf("%w: field %q", ErrSort, e.Key)
		}

		if _, dup := seen[e.Key]; dup {
			return nil, fmt.Errorf("%w: field %q repeated", ErrSort, e.Key)
		}

		seen[e.Key] = struct{}{}

		desc, err := sortDescending(e.Value)
		if err != nil {
			return nil, fmt.Errorf("%w: field %q: %w", ErrSort, e.Key, err)
		}

		keys = append(keys, sortKey{field: e.Key, desc: desc})
		if e.Key == tiebreakPath {
			// The configured identity is unique: later keys cannot break a tie.
			return keys, nil
		}
	}

	return append(keys, sortKey{field: tiebreakPath}), nil
}

// encodedProjection is a projection as BSON: raw is the encoded document and selectors reads it back with native BSON types.
type encodedProjection struct {
	raw       bson.Raw
	selectors bson.D
}

// encodeProjection encodes projection with reg and opts, the settings the filter is encoded with, and reads the bytes back, so the
// check sees what the server will see rather than the Go values.
func encodeProjection(projection bson.D, reg *bson.Registry, opts *options.BSONOptions) (encodedProjection, error) {
	if len(projection) == 0 {
		return encodedProjection{}, nil
	}

	var buf bytes.Buffer

	enc := bson.NewEncoder(bson.NewDocumentWriter(&buf))
	if reg != nil {
		enc.SetRegistry(reg)
	}

	if opts != nil {
		for _, o := range []struct {
			on    bool
			apply func()
		}{
			{opts.ErrorOnInlineDuplicates, enc.ErrorOnInlineDuplicates},
			{opts.IntMinSize, enc.IntMinSize},
			{opts.NilByteSliceAsEmpty, enc.NilByteSliceAsEmpty},
			{opts.NilMapAsEmpty, enc.NilMapAsEmpty},
			{opts.NilSliceAsEmpty, enc.NilSliceAsEmpty},
			{opts.OmitZeroStruct, enc.OmitZeroStruct},
			{opts.OmitEmpty, enc.OmitEmpty},
			{opts.StringifyMapKeysWithFmt, enc.StringifyMapKeysWithFmt},
			{opts.UseJSONStructTags, enc.UseJSONStructTags},
		} {
			if o.on {
				o.apply()
			}
		}
	}

	if err := enc.Encode(projection); err != nil {
		return encodedProjection{}, operationError{"keyset: encode projection", err}
	}

	var selectors bson.D
	if err := bson.Unmarshal(buf.Bytes(), &selectors); err != nil {
		return encodedProjection{}, operationError{"keyset: read projection", err}
	}

	return encodedProjection{raw: buf.Bytes(), selectors: selectors}, nil
}

// checkProjection rejects a projection that would return a document without the stored value of a sort field: an entry that
// touches a sort field — the field itself, an ancestor or a descendant of it — with anything but plain inclusion or exclusion
// ($literal, $slice, $elemMatch, an expression, a positional "field.$"), a plain exclusion of a sort field or of a field
// containing one, and an inclusion projection that names neither a sort field nor a field containing it. "_id" is returned by
// an inclusion projection unless it is excluded; once the projection names "_id" or one of its descendants, only the paths it
// selects are returned, so a sort field below "_id" must be covered like any other.
func checkProjection(projection bson.D, keys []sortKey) error {
	for _, e := range projection {
		path := strings.TrimSuffix(e.Key, ".$")

		// A computed "_id" rewrites the identity the whole document is read by, even when no sort key is below it.
		if _, plain := plainProjection(e.Value); path == idField && !plain {
			return fmt.Errorf("%w: %q", ErrProjection, e.Key)
		}

		for _, k := range keys {
			if !isRelatedPath(path, k.field) {
				continue
			}

			include, plain := plainProjection(e.Value)
			if path != e.Key || !plain || (!include && (path == k.field || isAncestorPath(path, k.field))) {
				return fmt.Errorf("%w: %q", ErrProjection, e.Key)
			}
		}
	}

	if !isInclusionProjection(projection) {
		return nil
	}

	for _, k := range keys {
		if (k.field == idField || isAncestorPath(idField, k.field)) && !namesID(projection) {
			continue // returned whole unless excluded, which the loop above refuses
		}

		if !slices.ContainsFunc(projection, func(e bson.E) bool {
			include, plain := plainProjection(e.Value)

			return plain && include && (e.Key == k.field || isAncestorPath(e.Key, k.field))
		}) {
			return fmt.Errorf("%w: %q not included", ErrProjection, k.field)
		}
	}

	return nil
}

// namesID reports whether projection has an entry for "_id" or one of its descendants.
func namesID(projection bson.D) bool {
	return slices.ContainsFunc(projection, func(e bson.E) bool {
		return e.Key == idField || isAncestorPath(idField, e.Key)
	})
}

// isAncestorPath reports whether the dotted path ancestor contains field.
func isAncestorPath(ancestor, field string) bool { return strings.HasPrefix(field, ancestor+".") }

// isRelatedPath reports whether path is field, an ancestor or a descendant of it.
func isRelatedPath(path, field string) bool {
	return path == field || isAncestorPath(path, field) || isAncestorPath(field, path)
}

// isInclusionProjection reports whether MongoDB returns only the fields projection names: it holds an entry other than "_id"
// that is not a plain exclusion or a $slice, or holds "_id" alone, included.
func isInclusionProjection(projection bson.D) bool {
	others, onlySlices, idIncluded := false, true, false

	for _, e := range projection {
		include, plain := plainProjection(e.Value)
		if e.Key == idField {
			idIncluded = plain && include

			continue
		}

		others = true

		if (plain && include) || (!plain && !isSliceProjection(e.Value)) {
			return true
		}

		if !isSliceProjection(e.Value) {
			onlySlices = false
		}
	}

	if others {
		// An explicit "_id" inclusion beside nothing but $slice entries makes the projection an inclusion one.
		return idIncluded && onlySlices
	}

	return idIncluded
}

// isSliceProjection reports whether v is a {$slice: …} projection, which returns the other fields.
func isSliceProjection(v any) bool {
	switch x := v.(type) {
	case bson.D:
		return len(x) == 1 && x[0].Key == "$slice" && isSliceOperand(x[0].Value)
	case bson.M:
		operand, ok := x["$slice"]

		return ok && len(x) == 1 && isSliceOperand(operand)
	default:
		return false
	}
}

// isSliceOperand reports whether v is a find $slice operand: a number, or a [skip, limit] pair of numbers. An operand with any other
// element, such as ["$tags", 2], makes $slice an aggregation expression, which turns the projection into an inclusion one.
func isSliceOperand(v any) bool {
	isNumber := func(x any) bool {
		if _, ok := x.(bson.Decimal128); ok {
			return true
		}

		switch reflect.ValueOf(x).Kind() { //nolint:exhaustive // every other kind is not a number
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			return true
		default:
			return false
		}
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		return rv.Len() == 2 && isNumber(rv.Index(0).Interface()) && isNumber(rv.Index(1).Interface())
	}

	return isNumber(v)
}

// maxDecimal128Coefficient is the largest canonical Decimal128 coefficient, 10^34 - 1 (34 nines).
var maxDecimal128Coefficient, _ = new(big.Int).SetString("9999999999999999999999999999999999", decimalBase)

// decimalBase is the base the digits of a Decimal128 coefficient are read in.
const decimalBase = 10

// decimal128Canonical reports whether d is a finite Decimal128 in canonical form. The combination bits 62-61 of the high word set
// to 11 are noncanonical for a finite value, and a coefficient beyond 34 digits is too: MongoDB reads both as zero while the driver
// formats them as another number.
func decimal128Canonical(d bson.Decimal128) bool {
	const combinationShift, combinationMask = 61, 3 // bits 62-61 of the high word

	high, _ := d.GetBytes()
	if high>>combinationShift&combinationMask == combinationMask {
		return false
	}

	coef, _, err := d.BigInt()

	return err == nil && coef.CmpAbs(maxDecimal128Coefficient) <= 0
}

// plainProjection reports whether v is a plain inclusion or exclusion (plain), and which (include).
func plainProjection(v any) (include, plain bool) {
	if d, ok := v.(bson.Decimal128); ok {
		// Decimal128 keeps its scale and the sign of a zero, so "1.00" and "-0" read by value, not by text; a noncanonical
		// encoding selects nothing plain.
		if !decimal128Canonical(d) {
			return false, false
		}

		r, ok := new(big.Rat).SetString(d.String())
		if !ok {
			return false, false // NaN or an infinity
		}

		one := r.Cmp(big.NewRat(1, 1)) == 0

		return one, one || r.Sign() == 0
	}

	rv := reflect.ValueOf(v)

	// A named type (bson.DateTime is an int64) may encode as something else, so only predeclared types select by value.
	if rv.IsValid() && rv.Type().PkgPath() != "" {
		return false, false
	}

	switch rv.Kind() { //nolint:exhaustive // every other kind is not a plain selector
	case reflect.Bool:
		return rv.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := rv.Int()

		return n == 1, n == 0 || n == 1
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n := rv.Uint()

		return n == 1, n == 0 || n == 1
	case reflect.Float32, reflect.Float64:
		f := rv.Float()

		return f == 1, f == 0 || f == 1
	default:
		return false, false
	}
}

// sortDescending reports whether a sort direction is descending.
func sortDescending(v any) (bool, error) {
	var n int64

	switch d := v.(type) {
	case int:
		n = int64(d)
	case int32:
		n = int64(d)
	case int64:
		n = d
	default:
		return false, fmt.Errorf("direction %v is not 1 or -1", v)
	}

	switch n {
	case 1:
		return false, nil
	case -1:
		return true, nil
	default:
		return false, fmt.Errorf("direction %d is not 1 or -1", n)
	}
}

func sortDirection(desc bool) int32 {
	if desc {
		return -1
	}

	return 1
}

// newBindings binds a token to the effective sort, the filter bytes FindPage executes and the subject.
func newBindings(filter bson.Raw, keys []sortKey, subject string) pagetoken.Bindings {
	var sortFP strings.Builder
	for _, k := range keys {
		sortFP.WriteString(strconv.Quote(k.field))

		if k.desc {
			sortFP.WriteString(":-1;")
		} else {
			sortFP.WriteString(":1;")
		}
	}

	return pagetoken.Bindings{Sort: sortFP.String(), Filter: filterFingerprint(filter), Subject: subject}
}

// filterFingerprint returns the BSON document {"f": filter}, the filter binding of every token issued so far, written around the
// prepared bytes rather than encoded again. BSON bytes, not Extended JSON: they keep every type tag, so an int32 and a
// {"$numberInt": …} document cannot share a fingerprint.
func filterFingerprint(filter bson.Raw) string {
	const header = bsonraw.LengthBytes + 3 // the document length, then the type, the key "f" and its terminator

	var fp strings.Builder

	fp.Grow(header + len(filter) + 1)

	var h [header]byte
	binary.LittleEndian.PutUint32(h[:], uint32(header+len(filter)+1)) //nolint:gosec // a prepared filter is at most 16 MiB
	h[bsonraw.LengthBytes] = byte(bson.TypeEmbeddedDocument)
	h[bsonraw.LengthBytes+1] = 'f'

	fp.Write(h[:])
	fp.Write(filter)
	fp.WriteByte(0)

	return fp.String()
}

// encodePosition returns the sort values of doc as a BSON array document, the token payload; a date must be aligned to
// precision.
func encodePosition(doc bson.Raw, keys []sortKey, precision time.Duration) ([]byte, error) {
	values := make(bson.A, 0, len(keys))
	for _, k := range keys {
		v, err := doc.LookupErr(strings.Split(k.field, ".")...)
		if err != nil || v.Type == bson.TypeNull || v.Type == bson.TypeArray || v.Type == bson.TypeUndefined {
			return nil, fmt.Errorf("%w: %q", ErrMissingKey, k.field)
		}

		if v.Type == bson.TypeDateTime {
			at := time.UnixMilli(v.DateTime()).UTC()
			if !at.Equal(at.Truncate(precision)) {
				return nil, fmt.Errorf("%w: timestamp %q is not aligned to %s", ErrMissingKey, k.field, precision)
			}
		}

		values = append(values, v)
	}

	payload, err := bson.Marshal(bson.D{{Key: "k", Value: values}})
	if err != nil {
		return nil, fmt.Errorf("keyset: encode page position: %w", err)
	}

	return payload, nil
}

// decodePosition parses a token payload into n sort values.
func decodePosition(payload []byte, n int) ([]bson.RawValue, error) {
	invalid := fmt.Errorf("keyset: decode page token: %w", pagetoken.ErrInvalidToken)

	raw := bson.Raw(payload)
	// A signer can supply arbitrary bytes. Require one complete document before
	// using the driver accessors, including for nested position values.
	if bsonraw.Walk(bson.TypeEmbeddedDocument, raw, len(raw), nil) != nil {
		return nil, invalid
	}

	arr, ok := raw.Lookup("k").ArrayOK()
	if !ok {
		return nil, invalid
	}

	values, err := arr.Values()
	if err != nil || len(values) != n {
		return nil, invalid
	}

	return values, nil
}

// withSeek restricts filter, a marshaled document, to the documents
// after the position values in the order of keys: (k1 > v1) or (k1 = v1 and
// k2 > v2) or …, with $lt for descending keys. A descending key also matches
// null and missing values, which sort after every value: $lt alone would skip
// them, and reading them instead makes a page that ends on one fail with
// [ErrMissingKey], as an ascending sort does where they sort first.
func withSeek(filter bson.Raw, keys []sortKey, values []bson.RawValue) bson.D {
	branches := make(bson.A, 0, len(keys))
	for i, k := range keys {
		branch := make(bson.D, 0, i+1)
		for j := range i {
			branch = append(branch, bson.E{Key: keys[j].field, Value: bson.D{{Key: "$eq", Value: values[j]}}})
		}

		if k.desc {
			branch = append(branch, bson.E{Key: "$or", Value: bson.A{
				bson.D{{Key: k.field, Value: bson.D{{Key: "$lt", Value: values[i]}}}},
				bson.D{{Key: k.field, Value: nil}},
			}})
		} else {
			branch = append(branch, bson.E{Key: k.field, Value: bson.D{{Key: "$gt", Value: values[i]}}})
		}

		branches = append(branches, branch)
	}

	seek := bson.D{{Key: "$or", Value: branches}}
	if isEmptyDocument(filter) {
		return seek
	}

	return bson.D{{Key: "$and", Value: bson.A{filter, seek}}}
}

// emptyDocumentLength is the length of a marshaled empty BSON document: the int32 length and the terminating NUL.
const emptyDocumentLength = 5

// isEmptyDocument reports whether raw is absent or the empty document.
func isEmptyDocument(raw bson.Raw) bool { return len(raw) <= emptyDocumentLength }
