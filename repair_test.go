// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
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

func TestDependentBlockRepairs(t *testing.T) {
	for _, limit := range []int64{1, 1 << 20} {
		for _, kind := range []string{"metadata", "response"} {
			before, after, media, option, trigger := "Foo: bar\n", "Foo: bar\r\n", ApplicationWarcFields, WithFixWarcFieldsBlockErrors(true), RepairWarcFields
			if kind == "response" {
				before = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n"
				after, media, option, trigger = before+"\r\n", ApplicationHttp, WithFixSyntaxErrors(true), RepairSyntax
			}
			for _, wrong := range []bool{true, false} {
				h := repairHeader(kind, media, len(before))
				initial := repairDigest(before)
				if wrong {
					initial = repairDigest("different")
				}
				h.Add(WarcBlockDigest, initial)
				r, v := rebuildForTest(t, h, before, option, WithRawBlockFallback(), WithBufferMaxMemBytes(limit), WithRepairReporting())
				defer checkClose(t, r)
				raw, err := r.Block().RawBytes()
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(raw)
				fields := r.WarcHeader()
				if err != nil || string(data) != after || fields.Get(ContentLength) != fmt.Sprint(len(after)) || fields.Get(WarcBlockDigest) != repairDigest(after) || fields.Has(WarcPayloadDigest) || fields.Has(WarcRecordID) {
					t.Fatalf("%s %q %v %v", fields, data, v, err)
				}
				var changes int
				for _, issue := range v {
					c, ok := errors.AsType[*RepairedError](issue)
					if !ok {
						continue
					}
					changes++
					if c.Dependent != (c.Category != trigger) || c.Dependent && c.TriggeredBy != trigger || (c.PreExisting != nil) != (wrong && c.Field == WarcBlockDigest) {
						t.Fatalf("%+v", *c)
					}
				}
				if changes != 3 {
					t.Fatal(v)
				}
			}
		}
	}
}

func BenchmarkOrderedRepair(b *testing.B) {
	body := "HTTP/1.1 200 OK\r\n\r\n" + strings.Repeat("a", 32768)
	h := repairHeader("response", ApplicationHttp, len(body))
	h.Add(WarcPayloadDigest, repairDigest("wrong"))
	for _, general := range []bool{false, true} {
		b.Run(fmt.Sprintf("general=%t", general), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				r, _ := rebuildForTest(b, h, body, WithRepairReporting(), WithFixDigest(true), WithAddMissingDigest(general), WithAddMissingRecordId(general), WithFixSyntaxErrors(general), WithFixContentLength(general), WithFixWarcFieldsBlockErrors(general))
				if err := r.Close(); err != nil {
					b.Fatal(err)
				}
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

func TestLegacyReaderSpillsOnce(t *testing.T) {
	const chunks = "5\r\nhello\r\n0\r\n\r\n"
	block := legacyHead + "\r\n" + chunks
	h := repairHeader("response", ApplicationHttp, len(block))
	h.Add(WarcPayloadDigest, repairDigest(chunks))
	var input strings.Builder
	input.WriteString("WARC/1.1\r\n")
	if _, err := h.Write(&input); err != nil {
		t.Fatal(err)
	}
	input.WriteString("\r\n" + block + "\r\n\r\n")
	dir := t.TempDir()
	reader, err := NewReader(strings.NewReader(input.String()), ReaderConfig{}, WithRawBlockFallback(), WithFixLegacyChunkedDigest(true), WithBufferMaxMemBytes(1), WithBufferTmpDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, reader)
	var out strings.Builder
	for rec, err := range reader.Records() {
		if err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatalf("spilled files %v, %v", files, err)
		}
		if _, err := WriteRecord(&out, rec.WarcRecord); err != nil {
			t.Fatal(err)
		}
		if err := rec.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != strings.Replace(input.String(), repairDigest(chunks), repairDigest("hello"), 1) {
		t.Fatal(out.String())
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("leaked files %v, %v", files, err)
	}
}

func TestContentLengthRepairGuards(t *testing.T) {
	for _, tc := range []struct {
		value     string
		duplicate bool
		want      string
	}{
		{"005", false, "005"},
		{"006", false, "5"},
		{"+5", false, "5"},
		{"invalid", false, "5"},
		{"9223372036854775808", false, "5"},
		{"006", true, "006"},
	} {
		h := repairHeader("resource", "text/plain", 5)
		h.Add(WarcRecordID, "<urn:example:record>")
		h.Set(ContentLength, tc.value)
		if tc.duplicate {
			h.Add(ContentLength, "5")
		}
		rec, findings := rebuildForTest(t, h, "block", WithFixContentLength(true), WithRepairReporting())
		fields := rec.WarcHeader()
		if fields.Get(ContentLength) != tc.want || fields.hasDuplicate(ContentLength) != tc.duplicate {
			t.Errorf("input %v: got %v, want length %q", h, fields, tc.want)
		}
		repaired := slices.ContainsFunc(findings, func(err error) bool {
			var action *RepairedError
			return errors.As(err, &action) && action.Category == RepairContentLength
		})
		if repaired != (tc.value != tc.want) {
			t.Errorf("input %v: unexpected repairs %v", h, findings)
		}
		checkClose(t, rec)
	}
}

func TestOrdinaryBuilderKeepsZeroRecordType(t *testing.T) {
	b := NewRecordBuilder(0)
	b.AddWarcHeader(WarcType, "resource")
	r, _, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, r)
	if r.Type() != 0 {
		t.Fatalf("ordinary builder inferred %v", r.Type())
	}
}

func TestResourceFieldsDigests(t *testing.T) {
	const body = "Title:    exact bytes\r\n\r\n"
	h := repairHeader("resource", ApplicationWarcFields, len(body))
	h.Add(WarcRecordID, "<urn:uuid:20add669-b781-4c66-977c-000000000001>")
	h.Add(WarcBlockDigest, repairDigest(body))
	r, issues := rebuildForTest(t, h, body, WithAddMissingDigest(true), WithRepairReporting())
	defer checkClose(t, r)
	if r.WarcHeader().Get(WarcPayloadDigest) != repairDigest(body) || len(issues) != 1 {
		t.Fatalf("missing payload digest: %v %v", r.WarcHeader(), issues)
	}
	for _, hash := range []func(string) string{repairDigest, func(s string) string { return fmt.Sprintf("sha1:%x", sha1.Sum([]byte(s))) }} {
		h.Set(WarcPayloadDigest, hash("wrong"))
		r, issues := rebuildForTest(t, h, body, WithFixDigest(true), WithRepairReporting())
		defer checkClose(t, r)
		if r.WarcHeader().Get(WarcPayloadDigest) != hash(body) || len(issues) != 1 {
			t.Fatalf("correction: %v %v", r.WarcHeader(), issues)
		}
		if more, err := r.ValidateDigest(); err != nil || len(more) != 0 {
			t.Fatalf("second validation: %v %v", more, err)
		}
	}
	h.Add(WarcSegmentNumber, "1")
	segment, _ := rebuildForTest(t, h, body, WithFixDigest(true))
	defer checkClose(t, segment)
	if segment.WarcHeader().Get(WarcPayloadDigest) != h.Get(WarcPayloadDigest) {
		t.Fatal("rewrote segmented payload digest")
	}
}

func TestResourceFieldsDependentDigests(t *testing.T) {
	const before, after = "Foo: bar\n", "Foo: bar\r\n"
	h := repairHeader("resource", ApplicationWarcFields, len(before))
	h.Add(WarcBlockDigest, repairDigest(before))
	h.Add(WarcPayloadDigest, fmt.Sprintf("sha1:%x", sha1.Sum([]byte("wrong"))))
	r, issues := rebuildForTest(t, h, before, WithFixWarcFieldsBlockErrors(true), WithRepairReporting())
	defer checkClose(t, r)
	if r.WarcHeader().Get(WarcBlockDigest) != repairDigest(after) || r.WarcHeader().Get(WarcPayloadDigest) != fmt.Sprintf("sha1:%x", sha1.Sum([]byte(after))) {
		t.Fatal(r.WarcHeader())
	}
	if !slices.ContainsFunc(issues, func(err error) bool {
		c, ok := err.(*RepairedError)
		return ok && c.Field == WarcPayloadDigest && c.Dependent && c.TriggeredBy == RepairWarcFields && c.PreExisting != nil
	}) {
		t.Fatal(issues)
	}
	h.Add(WarcPayloadDigest, repairDigest(before))
	b := NewRecordBuilderFromHeader(h, WithFixWarcFieldsBlockErrors(true))
	if _, err := b.WriteString(before); err != nil {
		t.Fatal(err)
	}
	if rec, _, err := b.Build(); err == nil {
		defer checkClose(t, rec)
		t.Fatal("edited block with ambiguous payload digest")
	}
}

func TestSkippedHTTPResourceDigests(t *testing.T) {
	const body = "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"
	for _, label := range []string{"", repairDigest("hello")} {
		h := repairHeader("resource", "application/http; msgtype=response", len(body))
		h.Add(WarcRecordID, "<urn:uuid:20add669-b781-4c66-977c-000000000001>")
		if label != "" {
			h.Add(WarcPayloadDigest, label)
		}
		r, issues := rebuildForTest(t, h, body, WithSkipParseBlock(), WithFixDigest(true), WithAddMissingDigest(true))
		defer checkClose(t, r)
		got := r.WarcHeader()
		if len(issues) != 0 || got.Get(WarcBlockDigest) != repairDigest(body) || got.Get(WarcPayloadDigest) != label || got.Has(WarcPayloadDigest) != (label != "") {
			t.Errorf("payload label %q: headers %v, findings %v", label, got, issues)
		}
		var wire strings.Builder
		if _, err := WriteRecord(&wire, r); err != nil {
			t.Fatal(err)
		}
		readDigestRecord(t, wire.String(), WithStrictValidation())
	}
}
