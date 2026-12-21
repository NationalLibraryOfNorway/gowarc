// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"

	"slices"
	"strings"
	"testing"
)

func repairHeader(kind, media string, length int) *WarcFields {
	h := &WarcFields{}
	h.Add("X-Tag", "one")
	h.Add(WarcType, kind)
	h.Add("X-Tag", "two")
	h.Add(WarcDate, "2026-01-01T00:00:00Z")
	h.Add(WarcTargetURI, "https://example.org/")
	h.Add(ContentType, media)
	h.AddInt(ContentLength, length)
	return h
}

func repairDigest(body string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))) }

func rebuildForTest(tb testing.TB, h *WarcFields, body string, opts ...WarcRecordOption) (WarcRecord, []error) {
	tb.Helper()
	b := NewRecordBuilderFromHeader(h, opts...)
	if _, err := b.WriteString(body); err != nil {
		tb.Fatal(err)
	}
	r, v, err := b.Build()
	if err != nil {
		tb.Fatal(err)
	}
	return r, v
}

func TestOrderedRepairOptions(t *testing.T) {
	h := repairHeader("resource", "text/plain", 123)
	h.Add(WarcBlockDigest, repairDigest("wrong"))
	for _, tc := range []struct {
		opt          WarcRecordOption
		category     RepairCategory
		field, value string
	}{
		{WithFixDigest(true), RepairIncorrectDigests, WarcBlockDigest, repairDigest("abc")},
		{WithAddMissingDigest(true), RepairMissingDigests, WarcPayloadDigest, repairDigest("abc")},
		{WithFixContentLength(true), RepairContentLength, ContentLength, "3"},
		{WithAddMissingRecordId(true), RepairMissingRecordID, WarcRecordID, "<urn:uuid:"},
	} {
		t.Run(string(tc.category), func(t *testing.T) {
			r, v := rebuildForTest(t, h, "abc", tc.opt, WithVersion(V1_0), WithRepairReporting())
			defer checkClose(t, r)
			fields := r.WarcHeader()
			if r.Type() != Resource || r.Version() != V1_0 || !strings.HasPrefix(fields.Get(tc.field), tc.value) {
				t.Fatal(fields)
			}
			for i, f := range *h {
				got := (*fields)[i]
				if got.Name != f.Name || got.Name != tc.field && got.Value != f.Value {
					t.Fatalf("field %d: %v", i, got)
				}
			}
			want := len(*h)
			if !h.Has(tc.field) {
				want++
			}
			if len(*fields) != want {
				t.Fatal(fields)
			}
			actions := 0
			for _, issue := range v {
				if c, ok := errors.AsType[*RepairedError](issue); ok {
					actions++
					if c.Category != tc.category || c.Dependent || c.Field != tc.field || c.Original != h.Get(tc.field) || c.Corrected != fields.Get(tc.field) || errors.Unwrap(c) != c.Err {
						t.Fatal(c)
					}
				}
			}
			if actions != 1 {
				t.Fatal(v)
			}
		})
	}
}

func TestResourceDigestAlgorithms(t *testing.T) {
	const body = "abc"
	h := repairHeader("resource", "text/plain", len(body))
	h.Add(WarcBlockDigest, repairDigest(body))
	h.Add(WarcPayloadDigest, fmt.Sprintf("sha1:%x", sha1.Sum([]byte("wrong"))))
	for _, limit := range []int64{1, 1024} {
		r, issues := rebuildForTest(t, h, body, WithFixDigest(true), WithRepairReporting(), WithBufferMaxMemBytes(limit))
		defer checkClose(t, r)
		if r.WarcHeader().Get(WarcBlockDigest) != repairDigest(body) ||
			r.WarcHeader().Get(WarcPayloadDigest) != fmt.Sprintf("sha1:%x", sha1.Sum([]byte(body))) {
			t.Fatal(r.WarcHeader())
		}
		g := r.Block().(*genericBlock)
		if g.resourceDigest.count != int64(len(body)) || g.blockDigest.count != int64(len(body)) {
			t.Fatal("resource was hashed more than once")
		}
		if len(issues) != 2 { // missing ID and corrected payload
			t.Fatal(issues)
		}
		if more, err := r.ValidateDigest(); err != nil || len(more) != 0 {
			t.Fatalf("second validation: %v %v", more, err)
		}
	}
}

func TestOrderedLengthAndAmbiguousDigests(t *testing.T) {
	h := repairHeader("resource", "text/plain", 3)
	h.Delete(ContentLength)
	h.Add(WarcBlockDigest, repairDigest("wrong"))
	h.Add(WarcBlockDigest, repairDigest("abc"))
	for _, add := range []bool{false, true} {
		r, issues := rebuildForTest(t, h, "abc", WithFixDigest(true), WithAddMissingContentLength(add), WithRepairReporting())
		defer checkClose(t, r)
		fields := r.WarcHeader()
		if fields.Has(ContentLength) != add || add && fields.Get(ContentLength) != "3" ||
			!slices.Equal(fields.GetAll(WarcBlockDigest), h.GetAll(WarcBlockDigest)) {
			t.Fatal(fields)
		}
		count := 0
		for _, issue := range issues {
			if c, ok := issue.(*RepairedError); ok {
				count++
				if c.Category != RepairContentLength {
					t.Fatal(c)
				}
			}
		}
		if (count == 1) != add {
			t.Fatal(issues)
		}
	}
}
