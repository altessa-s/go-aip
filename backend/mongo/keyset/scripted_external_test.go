// Copyright 2026 ALTESSA SOLUTIONS INC.
// Use of this source code is governed by the MIT license that can be found in
// the LICENSE file.

package keyset_test

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/xoptions"

	"github.com/altessa-s/go-aip/backend/mongo/keyset"
	"github.com/altessa-s/go-aip/pagination/pagetoken"
)

// scripted returns a collection whose server replies are the given documents, in order, and the find commands it receives.
func scripted(t *testing.T, reg *bson.Registry, replies ...bson.D) (*mongo.Collection, *[]bson.Raw) {
	t.Helper()

	finds := &[]bson.Raw{}
	opts := options.Client().SetMonitor(&event.CommandMonitor{
		Started: func(_ context.Context, e *event.CommandStartedEvent) {
			if e.CommandName == "find" {
				*finds = append(*finds, bytes.Clone(e.Command))
			}
		},
	})

	if reg != nil {
		opts.SetRegistry(reg)
	}

	if err := xoptions.SetInternalClientOptions(opts, "deployment", drivertest.NewMockDeployment(replies...)); err != nil {
		t.Fatal(err)
	}

	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

	return client.Database("fixtures").Collection("items"), finds
}

func cursorReply(id int64, key string, docs ...bson.D) bson.D {
	batch := make(bson.A, 0, len(docs))
	for _, d := range docs {
		batch = append(batch, d)
	}

	return bson.D{{Key: "ok", Value: 1}, {Key: "cursor", Value: bson.D{{Key: "id", Value: id}, {Key: "ns", Value: "fixtures.items"}, {Key: key, Value: batch}}}}
}

// A collection registry that reorders bson.D keys must not reorder the sort the seek predicate was built for.
func TestFindSendsTheSortInKeyOrder(t *testing.T) {
	t.Parallel()

	plain := bson.NewRegistry()
	reg := bson.NewRegistry()
	reg.RegisterTypeEncoder(reflect.TypeFor[bson.D](), bson.ValueEncoderFunc(func(_ bson.EncodeContext, vw bson.ValueWriter, v reflect.Value) error {
		d := slices.Clone(v.Interface().(bson.D))
		slices.SortFunc(d, func(a, b bson.E) int { return bytes.Compare([]byte(a.Key), []byte(b.Key)) })

		dw, err := vw.WriteDocument()
		if err != nil {
			return err
		}

		for _, e := range d {
			ew, err := dw.WriteDocumentElement(e.Key)
			if err != nil {
				return err
			}

			enc, err := plain.LookupEncoder(reflect.TypeOf(e.Value))
			if err != nil {
				return err
			}

			if err := enc.EncodeValue(bson.EncodeContext{Registry: plain}, ew, reflect.ValueOf(e.Value)); err != nil {
				return err
			}
		}

		return dw.WriteDocumentEnd()
	}))

	coll, finds := scripted(t, reg, cursorReply(0, "firstBatch", bson.D{{Key: "_id", Value: int32(1)}, {Key: "rank", Value: int32(1)}}))
	if _, err := keyset.FindPage[bson.Raw](t.Context(), coll, nil, keyset.Query{Sort: bson.D{{Key: "rank", Value: 1}}, Registry: reg}); err != nil {
		t.Fatal(err)
	}

	want, err := bson.Marshal(bson.D{{Key: "rank", Value: int32(1)}, {Key: "_id", Value: int32(1)}})
	if err != nil {
		t.Fatal(err)
	}

	if len(*finds) != 1 {
		t.Fatalf("got %d find commands, want 1", len(*finds))
	}

	if got := (*finds)[0].Lookup("sort").Document(); !bytes.Equal(got, want) {
		t.Fatalf("sort %v, want %v", got, bson.Raw(want))
	}
}

// The look-ahead document may arrive in a getMore reply; the continuation still reads the last document of the page.
func TestFindPageTokenFromALaterBatch(t *testing.T) {
	t.Parallel()

	coll, finds := scripted(t, nil,
		cursorReply(5, "firstBatch", bson.D{{Key: "_id", Value: int32(9)}, {Key: "rank", Value: int32(5)}}),
		cursorReply(0, "nextBatch", bson.D{{Key: "_id", Value: int32(11)}, {Key: "rank", Value: int32(7)}}),
		cursorReply(0, "firstBatch"),
	)

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	signer, err := pagetoken.New(bytes.Repeat([]byte{0x42}, 32), pagetoken.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}

	q := keyset.Query{Sort: bson.D{{Key: "rank", Value: 1}}, Limit: 1, Subject: "fixture-reader"}

	page, err := keyset.FindPage[bson.Raw](t.Context(), coll, signer, q)
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Items) != 1 || page.Next == "" {
		t.Fatalf("got %d items and token %q, want one item and a token", len(page.Items), page.Next)
	}

	// The token resumes after the returned document (rank 5, _id 9), not after the look-ahead one (rank 7, _id 11).
	q.After = page.Next
	if _, err = keyset.FindPage[bson.Raw](t.Context(), coll, signer, q); err != nil {
		t.Fatal(err)
	}

	if len(*finds) != 2 {
		t.Fatalf("got %d find commands, want 2", len(*finds))
	}

	want, err := bson.Marshal(bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "rank", Value: bson.D{{Key: "$gt", Value: int32(5)}}}},
		bson.D{{Key: "rank", Value: bson.D{{Key: "$eq", Value: int32(5)}}}, {Key: "_id", Value: bson.D{{Key: "$gt", Value: int32(9)}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	if got := (*finds)[1].Lookup("filter").Document(); !bytes.Equal(got, want) {
		t.Fatalf("seek predicate %v, want %v", got, bson.Raw(want))
	}
}
