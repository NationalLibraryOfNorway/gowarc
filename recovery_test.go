// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/klauspost/compress/gzip"
)

func checkRaw(t *testing.T, rec WarcRecord, want string) {
	t.Helper()
	r, err := rec.Block().RawBytes()
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil || string(data) != want {
		t.Fatalf("raw %q, error %v, want %q", data, err, want)
	}
}

func TestIncompleteRecord(t *testing.T) {
	wire := framingRecord()
	start := strings.TrimSuffix(wire, "block\r\n\r\n")
	compressed := headerOnlyGzip(t, wire)
	for _, tc := range []struct {
		name, tail, body string
		stage            FramingStage
	}{
		{"signature", "WARC", "", WARCSignature},
		{"gzip signature", "\x1f", "", GzipSignature},
		{"gzip header", "\x1f\x8b\x08", "", GzipHeader},
		{"version", "WARC/1", "", RecordVersion},
		{"header", "WARC/1.1\r\nWARC-Type: res", "", RecordHeader},
		{"empty block", start, "", RecordBlock},
		{"short block", start + "bl", "bl", RecordBlock},
		{"missing marker", start + "block", "block", RecordTerminator},
		{"partial marker", start + "block\r\n\r", "block", RecordTerminator},
		{"gzip short block", string(headerOnlyGzip(t, start+"blo")), "blo", RecordBlock},
		{"gzip missing marker", string(headerOnlyGzip(t, start+"block")), "block", RecordTerminator},
		{"gzip trailer", string(compressed[:len(compressed)-3]), "block", GzipTrailer},
	} {
		for _, mode := range []string{"default", "partial", "header-only", "raw fallback"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				const base = 42
				dir := t.TempDir()
				input := iotest.OneByteReader(strings.NewReader(wire + "\n" + tc.tail))
				opts := []WarcRecordOption{WithBufferMaxMemBytes(1), WithBufferTmpDir(dir)}
				switch mode {
				case "partial":
					opts = append(opts, WithPartialRecords())
				case "header-only":
					opts = append(opts, WithHeaderOnly())
				case "raw fallback":
					opts = append(opts, WithRawBlockFallback())
				}
				r, err := NewWarcFileReaderFromStream(input, base, opts...)
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, r)
				first, err := r.Next()
				if err != nil {
					t.Fatal(err)
				}
				if mode != "header-only" {
					checkRaw(t, first.WarcRecord, "block")
				}
				checkClose(t, first)
				rec, err := r.Next()
				if rec.Offset != int64(base+len(wire)+1) {
					t.Fatalf("offset %d", rec.Offset)
				}
				var incomplete *IncompleteRecordError
				var framing *RecordFramingError
				if !errors.As(err, &incomplete) || !incomplete.Final || incomplete.Stage != tc.stage ||
					!errors.As(err, &framing) || framing.Stage != tc.stage || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("wrong error: %T %v", err, err)
				}
				haveHeader := tc.stage == RecordBlock || tc.stage == RecordTerminator || tc.stage == GzipTrailer
				expected, actual := int64(-1), int64(-1)
				if haveHeader {
					expected, actual = 5, int64(len(tc.body))
				}
				if incomplete.Expected != expected || incomplete.Actual != actual {
					t.Fatalf("lengths %d/%d, want %d/%d", incomplete.Actual, incomplete.Expected, actual, expected)
				}
				if mode == "partial" && haveHeader {
					if rec.WarcRecord == nil {
						t.Fatal("missing partial record")
					}
					checkRaw(t, rec.WarcRecord, tc.body)
					h := rec.WarcRecord.WarcHeader()
					if h.Has(WarcTruncated) || h.Has(WarcBlockDigest) || h.Has(WarcPayloadDigest) || h.Get(ContentLength) != "5" {
						t.Fatalf("modified header: %v", h)
					}
					checkClose(t, rec)
				} else if rec.WarcRecord != nil {
					t.Fatal("unexpected record")
				}
				if rec.Size != int64(len(tc.tail)) {
					t.Fatalf("size %d, want %d", rec.Size, len(tc.tail))
				}
				if _, err := r.Next(); err != io.EOF {
					t.Fatalf("after incomplete record: %v", err)
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Fatalf("temp files: %v, %v", entries, err)
				}
			})
		}
	}
}

func TestIncompleteRecordExcludesReadAndIntegrityFailures(t *testing.T) {
	short := strings.TrimSuffix(framingRecord(), "ck\r\n\r\n")
	member := string(headerOnlyGzip(t, short))
	bad := headerOnlyGzip(t, framingRecord())
	bad[len(bad)-8] ^= 1
	storage := errors.New("storage failure")
	for _, opts := range [][]WarcRecordOption{nil, {WithPartialRecords()}, {WithRawBlockFallback(), WithPartialRecords()}} {
		for _, tc := range []struct {
			data          string
			readErr, want error
		}{
			{short + "ck!", nil, io.ErrUnexpectedEOF},
			{string(bad), nil, gzip.ErrChecksum},
			{"junk", nil, ErrNoRecord},
			{short, storage, storage},
			{short, io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
			{member, storage, storage},
			{member[:len(member)-2], io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
		} {
			var input io.Reader = strings.NewReader(tc.data)
			if tc.readErr != nil {
				input = io.MultiReader(input, iotest.ErrReader(tc.readErr))
			}
			rec, _, _, err := NewUnmarshaler(opts...).Unmarshal(bufio.NewReader(input))
			var incomplete *IncompleteRecordError
			if rec != nil || errors.As(err, &incomplete) || !errors.Is(err, tc.want) {
				t.Errorf("got %v, %v, want %v", rec, err, tc.want)
			}
		}
	}
}

func TestIncompleteRecordInEarlierMember(t *testing.T) {
	short := strings.TrimSuffix(framingRecord(), "ck\r\n\r\n")
	member := string(headerOnlyGzip(t, short))
	for _, partial := range []bool{false, true} {
		var opts []WarcRecordOption
		if partial {
			opts = append(opts, WithPartialRecords())
		}
		r, err := NewWarcFileReaderFromStream(strings.NewReader(member+string(headerOnlyGzip(t, framingRecord()))), 0, opts...)
		if err != nil {
			t.Fatal(err)
		}
		defer checkClose(t, r)
		rec, err := r.Next()
		var incomplete *IncompleteRecordError
		if !errors.As(err, &incomplete) || incomplete.Final || rec.Size != int64(len(member)) || (rec.WarcRecord != nil) != partial {
			t.Fatalf("earlier member: %+v %v", rec, err)
		}
		next, err := r.Next()
		if err != nil || next.Offset != int64(len(member)) {
			t.Fatalf("next: %+v %v", next, err)
		}
		checkRaw(t, next.WarcRecord, "block")
		checkClose(t, next)
		if partial {
			checkRaw(t, rec.WarcRecord, "blo")
			checkClose(t, rec)
		}
	}
}

func TestPartialRecordsRequireFullReads(t *testing.T) {
	opts := []WarcRecordOption{WithHeaderOnly(), WithPartialRecords()}
	if _, err := NewWarcFileReaderFromStream(strings.NewReader(""), 0, opts...); err == nil {
		t.Fatal("accepted incompatible options")
	}
	b := bufio.NewReader(strings.NewReader(framingRecord()))
	if _, _, _, err := NewUnmarshaler(opts...).Unmarshal(b); err == nil {
		t.Fatal("accepted incompatible options")
	}
	if _, err := b.Peek(len(framingRecord())); err != nil {
		t.Fatal("invalid configuration consumed input")
	}
}

func TestPartialHTTPPreservesMetadata(t *testing.T) {
	const body = "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhello"
	const fields = "Content-Length: 150\r\nWARC-Truncated: time\r\nWARC-Payload-Digest: sha1:OLD\r\nWARC-Block-Digest: sha1:OLD\r\n"
	wire := headerOnlyWire("response", "application/http;msgtype=response", fields, body)
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := io.WriteString(w, wire); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	partial := buf.String()
	checkClose(t, w)
	for _, input := range []string{wire, partial} {
		r, err := NewWarcFileReaderFromStream(strings.NewReader(input), 0, WithPartialRecords(), WithRawBlockFallback(), WithFixContentLength(true), WithFixDigest(true), WithAddMissingDigest(true))
		if err != nil {
			t.Fatal(err)
		}
		defer checkClose(t, r)
		count := 0
		for rec, err := range r.Records() {
			count++
			var incomplete *IncompleteRecordError
			var short *ContentLengthError
			if !errors.As(err, &incomplete) || !incomplete.Final || !errors.As(err, &short) ||
				short.Actual != int64(len(body)) || short.Expected != 150 || rec.WarcRecord == nil {
				t.Fatalf("wrong partial record: %v, %v", rec, err)
			}
			checkRaw(t, rec.WarcRecord, body)
			h := rec.WarcRecord.WarcHeader()
			if h.Get(WarcPayloadDigest) != "sha1:OLD" || h.Get(WarcBlockDigest) != "sha1:OLD" ||
				h.Get(WarcTruncated) != "time" || h.Get(ContentLength) != "150" || rec.Size != int64(len(input)) {
				t.Errorf("changed metadata: %v, size %d", h, rec.Size)
			}
			if _, err := rec.WarcRecord.ValidateDigest(); err != incomplete {
				t.Fatal("partial record treated as complete")
			}
			if _, err := rec.WarcRecord.CreateRevisitRef(ProfileIdenticalPayloadDigestV1_1); err != incomplete {
				t.Fatal("partial donor")
			}
			if _, err := rec.WarcRecord.ToRevisitRecord(&RevisitRef{}); err != incomplete {
				t.Fatal("partial revisit")
			}
			checkClose(t, rec)
		}
		if count != 1 {
			t.Fatalf("got %d records", count)
		}
	}
}

func TestPartialRecordRequiresTrustworthyLength(t *testing.T) {
	for _, fields := range []string{"", "Content-Length: -2\r\n", "Content-Length: 7\r\nContent-Length: 7\r\n"} {
		wire := headerOnlyWire("resource", "text/plain", fields, "short")
		u := NewUnmarshaler(WithNoValidation(), WithPartialRecords())
		rec, _, _, err := u.Unmarshal(bufio.NewReader(strings.NewReader(wire)))
		var field *HeaderFieldError
		if rec != nil || !errors.As(err, &field) {
			t.Errorf("fields %q: %v %v", fields, rec, err)
		}
	}
}

func TestRawBlockFallback(t *testing.T) {
	const chunked = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"
	const valid = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	for _, tc := range []struct {
		name, kind, media, body string
	}{
		{"short HTTP", "response", ApplicationHttp, "bad"},
		{"malformed HTTP", "response", ApplicationHttp, "HTTP/1.1 broken\r\n\r\nhello"},
		{"missing header separator", "request", ApplicationHttp, "GET / HTTP/1.1\r\n"},
		{"incomplete chunk", "response", ApplicationHttp, chunked + "5\r\nabc"},
		{"malformed fields", "metadata", ApplicationWarcFields, "not a field\r\n\r\n"},
	} {
		for _, policy := range []WarcRecordOption{WithNoValidation(), WithStrictValidation()} {
			t.Run(tc.name, func(t *testing.T) {
				makeWire := func(kind, media, body string) string {
					return headerOnlyWire(kind, media, fmt.Sprintf("Content-Length: %d\r\n", len(body)), body) + "\r\n\r\n"
				}
				wire := makeWire(tc.kind, tc.media, tc.body)
				second := makeWire("response", ApplicationHttp, valid)
				opts := []WarcRecordOption{WithRawBlockFallback(), policy, WithBufferMaxMemBytes(1), WithAddMissingDigest(true), WithFixSyntaxErrors(true)}
				input := string(headerOnlyGzip(t, wire)) + second
				reader, err := NewWarcFileReaderFromStream(strings.NewReader(input), 0, opts...)
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, reader)
				rec, err := reader.Next()
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, rec)
				var fallback *RawBlockFallbackError
				if !errors.As(errors.Join(rec.Validation...), &fallback) {
					t.Fatalf("missing fallback: %v", rec.Validation)
				}
				if _, ok := rec.WarcRecord.Block().(PayloadBlock); ok {
					t.Fatal("unexpected payload")
				}
				h := rec.WarcRecord.WarcHeader()
				if h.Has(WarcPayloadDigest) || h.Get(WarcBlockDigest) != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(tc.body))) {
					t.Fatal(h)
				}
				if _, err := rec.WarcRecord.CreateRevisitRef(ProfileIdenticalPayloadDigestV1_1); !errors.Is(err, ErrMissingPayloadDigest) {
					t.Fatal(err)
				}
				healthy, err := reader.Next()
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, healthy)
				if _, ok := healthy.WarcRecord.Block().(HttpResponseBlock); !ok || len(healthy.Validation) != 0 {
					t.Fatalf("healthy block: %T, %v", healthy.WarcRecord.Block(), healthy.Validation)
				}
				checkRaw(t, healthy.WarcRecord, valid)
				checkRaw(t, rec.WarcRecord, tc.body)
				var serialized bytes.Buffer
				if _, _, err := NewMarshaler().Marshal(&serialized, rec.WarcRecord, 0); err != nil {
					t.Fatal(err)
				}
				if !strings.HasSuffix(serialized.String(), "\r\n\r\n"+tc.body+"\r\n\r\n") {
					t.Fatal("stored block changed")
				}
			})
		}
	}
}

func TestRawFallbackFailureBoundaries(t *testing.T) {
	wire := headerOnlyWire("response", ApplicationHttp, "Content-Length: 3\r\n", "bad") + "\r\n\r\n"
	if _, err := NewWarcFileReaderFromStream(strings.NewReader(wire), 0, WithHeaderOnly(), WithRawBlockFallback()); err == nil {
		t.Fatal("expected incompatible options")
	}
	u := NewUnmarshaler(WithRawBlockFallback(), WithPartialRecords(), WithBufferMaxMemBytes(1), WithBufferTmpDir(t.TempDir()+"/missing"))
	rec, _, _, err := u.Unmarshal(bufio.NewReader(strings.NewReader(wire)))
	if rec != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost buffer error: %v", err)
	}
	u = NewUnmarshaler(WithRawBlockFallback(), WithSkipParseBlock(), WithNoValidation())
	rec, _, validation, err := u.Unmarshal(bufio.NewReader(strings.NewReader(wire)))
	if err != nil || len(validation) != 0 {
		t.Fatalf("explicit skip: %v %v", validation, err)
	}
	checkRaw(t, rec, "bad")
	checkClose(t, rec)
	bad := strings.Replace(wire, "Content-Length: 3", "WARC-Block-Digest: sha256:"+strings.Repeat("0", 64)+"\r\nContent-Length: 3", 1)
	_, _, _, err = NewUnmarshaler(WithRawBlockFallback(), WithStrictValidation()).Unmarshal(bufio.NewReader(strings.NewReader(bad)))
	var digest *DigestError
	if !errors.As(err, &digest) {
		t.Fatalf("lost strict digest error: %v", err)
	}
	_, _, _, err = NewUnmarshaler(WithRawBlockFallback()).Unmarshal(bufio.NewReader(strings.NewReader(wire[:len(wire)-5])))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost truncation: %v", err)
	}
}
