// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/klauspost/compress/gzip"
)

func headerOnlyWire(recordType, contentType, fields, block string) string {
	return "WARC/1.1\r\nWARC-Type: " + recordType +
		"\r\nWARC-Record-ID: <urn:uuid:d7ae5c10-e6b3-4d27-967d-34780c58ba39>" +
		"\r\nWARC-Date: 2026-12-09T00:00:00Z\r\n" +
		"WARC-Target-URI: https://example.org/\r\nContent-Type: " + contentType + "\r\n" +
		fields + "\r\n" + block
}

func headerOnlyGzip(t *testing.T, record string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := io.WriteString(w, record); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWithHeaderOnlyOffsets(t *testing.T) {
	body := "some\r\n\r\nWARC/1.1\r\nblock"
	first := headerOnlyWire("resource", "text/plain", fmt.Sprintf("Content-Length: %d\r\n", len(body)), body) + "\r\n\r\n"
	second := headerOnlyWire("resource", "text/plain", "Content-Length: 0\r\n", "") + "\r\n\r\n"

	for _, compressed := range []bool{false, true} {
		t.Run(fmt.Sprintf("gzip=%t", compressed), func(t *testing.T) {
			a, b := []byte(first), []byte(second)
			if compressed {
				a, b = headerOnlyGzip(t, first), headerOnlyGzip(t, second)
			}
			const prefix = "skip"
			raw := append(append([]byte(prefix), a...), b...)
			full, err := NewReader(bytes.NewReader(raw), ReaderConfig{Offset: int64(len(prefix))})
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, full)
			scan, err := NewReader(bytes.NewReader(raw), ReaderConfig{Offset: int64(len(prefix))}, WithHeaderOnly())
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, scan)

			offset := int64(len(prefix))
			for _, size := range []int{len(a), len(b)} {
				got, err := scan.Next()
				if err != nil {
					t.Fatal(err)
				}
				want, err := full.Next()
				if err != nil {
					t.Fatal(err)
				}
				if got.Offset != offset || got.Size != int64(size) || got.Size != want.Size || got.Offset != want.Offset {
					t.Errorf("got offset %d and size %d, want %d and %d", got.Offset, got.Size, offset, size)
				}
				if got.WarcRecord.Block() != nil || got.WarcRecord.Type() != want.WarcRecord.Type() ||
					got.WarcRecord.Version() != want.WarcRecord.Version() ||
					!reflect.DeepEqual(got.WarcRecord.WarcHeader(), want.WarcRecord.WarcHeader()) ||
					!equalValidation(got.Validation, want.Validation) {
					t.Errorf("header-only result differs from full read: %#v", got)
				}
				checkClose(t, got)
				checkClose(t, want)
				offset += int64(size)
			}
			if _, err := scan.Next(); err != io.EOF {
				t.Errorf("got %v, want EOF", err)
			}
		})
	}
}

func TestWithHeaderOnlyValidation(t *testing.T) {
	const digest = "sha1:0000000000000000000000000000000000000000"
	raw := headerOnlyWire("response", "application/http; msgtype=response",
		"Content-Length: 8\r\nWARC-Block-Digest: "+digest+"\r\n", "bad HTTP") + "\r\n\r\n"

	for _, opts := range [][]WarcRecordOption{
		{WithHeaderOnly(), WithStrictValidation(), WithBlockErrorPolicy(ErrFail), WithFixDigest(true), WithAddMissingDigest(true)},
		{WithNoValidation(), WithHeaderOnly()},
	} {
		record, _, warnings, err := testDecoder(opts...).read(bufio.NewReader(strings.NewReader(raw)))
		if err != nil || len(warnings) != 0 {
			t.Fatalf("header-only read: error %v, warnings %v", err, warnings)
		}
		if record.Block() != nil || record.WarcHeader().Get(WarcBlockDigest) != digest || record.WarcHeader().Has(WarcPayloadDigest) {
			t.Fatalf("unexpected header-only result: %v", record)
		}
		checkClose(t, record)
	}

	record, _, warnings, err := testDecoder(WithSkipParseBlock()).read(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, record)
	if _, ok := errors.AsType[*DigestError](errors.Join(warnings...)); !ok {
		t.Errorf("skip-parse warnings = %v, want a digest mismatch", warnings)
	}

	badHeader := strings.Replace(raw, digest, "malformed", 1)
	_, _, _, err = testDecoder(WithHeaderOnly(), WithStrictValidation()).read(bufio.NewReader(strings.NewReader(badHeader)))
	var field *HeaderFieldError
	if !errors.As(err, &field) || field.FieldName != WarcBlockDigest {
		t.Errorf("got %v, want a digest header error", err)
	}
}

func TestWithHeaderOnlyLength(t *testing.T) {
	for _, fields := range []string{"", "Content-Length: x\r\n", "Content-Length: -1\r\n",
		"Content-Length: +1\r\n", "Content-Length: 9223372036854775808\r\n"} {
		raw := headerOnlyWire("resource", "text/plain", fields, "\r\n\r\n")
		_, _, _, err := testDecoder(WithHeaderOnly(), WithNoValidation()).read(bufio.NewReader(strings.NewReader(raw)))
		var field *HeaderFieldError
		if !errors.As(err, &field) || field.FieldName != ContentLength {
			t.Errorf("fields %q: got %v, want a Content-Length error", fields, err)
		}
	}
	short := headerOnlyWire("resource", "text/plain", "Content-Length: 7\r\n", "abc")
	for _, raw := range [][]byte{[]byte(short), headerOnlyGzip(t, short)} {
		reader, err := NewReader(bytes.NewReader(raw), ReaderConfig{}, WithHeaderOnly(), WithNoValidation())
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for rec, err := range reader.Records() {
			count++
			var length *ContentLengthError
			if rec.WarcRecord != nil || !errors.Is(err, io.ErrUnexpectedEOF) ||
				!errors.As(err, &length) || length.Expected != 7 || length.Actual != 3 {
				t.Errorf("got record %v, error %v, want short block error", rec.WarcRecord, err)
			}
		}
		if count != 1 {
			t.Errorf("iterator yielded %d results, want one error", count)
		}
		checkClose(t, reader)
	}
}

func TestRecordTerminatorPolicies(t *testing.T) {
	first := strings.TrimSuffix(framingRecord(), "\r\n\r\n")
	for _, marker := range []string{"", "\n\n"} {
		for _, headerOnly := range []bool{false, true} {
			for _, policy := range []ErrorPolicy{ErrIgnore, ErrWarn, ErrFail} {
				t.Run(fmt.Sprintf("marker=%q/headerOnly=%t/policy=%d", marker, headerOnly, policy), func(t *testing.T) {
					opts := []WarcRecordOption{WithSpecViolationPolicy(policy)}
					if headerOnly {
						opts = append(opts, WithHeaderOnly())
					}
					data := bufio.NewReader(strings.NewReader(first + marker + framingRecord()))
					u := testDecoder(opts...)
					record, _, warnings, err := u.read(data)
					if record != nil {
						defer checkClose(t, record)
					}
					switch policy {
					case ErrFail:
						if err == nil || !strings.Contains(err.Error(), "end of record marker") || record != nil {
							t.Fatalf("got %v, %v, want delimiter error", record, err)
						}
					case ErrWarn:
						if err != nil || record == nil || len(warnings) != 1 || !strings.Contains(warnings[0].Error(), "end of record marker") {
							t.Fatalf("got error %v and warnings %v, want one delimiter warning", err, warnings)
						}
					case ErrIgnore:
						if err != nil || record == nil || len(warnings) != 0 {
							t.Fatalf("got %v, %v, %v", record, warnings, err)
						}
					}
					next, offset, _, err := u.read(data)
					if err != nil || offset != int64(len(marker)) {
						t.Fatalf("next record offset %d, error %v", offset, err)
					}
					checkClose(t, next)
				})
			}
		}
	}
}

func TestWithHeaderOnlyReadError(t *testing.T) {
	readErr := errors.New("storage read failed")
	for _, block := range []string{"a", "abc"} {
		raw := headerOnlyWire("resource", "text/plain", "Content-Length: 3\r\n", block)
		input := io.MultiReader(strings.NewReader(raw), iotest.ErrReader(readErr))
		record, _, _, err := testDecoder(WithHeaderOnly(), WithNoValidation()).read(bufio.NewReader(input))
		if record != nil || !errors.Is(err, readErr) {
			t.Errorf("block %q: got record %v, error %v, want %v", block, record, err, readErr)
		}
	}
}

func TestWithHeaderOnlyGzipTrailer(t *testing.T) {
	raw := headerOnlyGzip(t, headerOnlyWire("resource", "text/plain", "Content-Length: 5\r\n", "block")+"\r\n\r\n")
	for _, test := range []struct {
		name        string
		byteFromEnd int
		err         error
	}{
		{"CRC", 8, gzip.ErrChecksum},
		{"size", 4, gzip.ErrChecksum},
		{"truncated", 0, io.ErrUnexpectedEOF},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := bytes.Clone(raw)
			if test.byteFromEnd == 0 {
				bad = bad[:len(bad)-1]
			} else {
				bad[len(bad)-test.byteFromEnd] ^= 1
			}
			record, _, _, err := testDecoder(WithHeaderOnly(), WithStrictValidation()).read(bufio.NewReader(bytes.NewReader(bad)))
			if record != nil || !errors.Is(err, test.err) {
				t.Fatalf("got record %v and error %v, want %v", record, err, test.err)
			}
		})
	}
}

func TestWithHeaderOnlyBlockUnavailable(t *testing.T) {
	const profile = ProfileServerNotModifiedV1_1
	raw := headerOnlyWire("revisit", "text/plain", "Content-Length: 0\r\nWARC-Profile: "+profile+"\r\n", "") + "\r\n\r\n"
	data := bufio.NewReader(strings.NewReader(raw))
	record, _, _, err := testDecoder(WithHeaderOnly()).read(data)
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, record)
	ref, err := record.RevisitRef()
	if err != nil || ref.Profile != profile {
		t.Fatalf("got reference %v, error %v", ref, err)
	}
	var out bytes.Buffer
	if size, err := WriteRecord(&out, record); !errors.Is(err, ErrBlockUnavailable) || size != 0 || out.Len() != 0 {
		t.Errorf("marshal wrote %d bytes and returned %v", size, err)
	}
	if _, err := record.ValidateDigest(); !errors.Is(err, ErrBlockUnavailable) {
		t.Errorf("ValidateDigest returned %v", err)
	}
	if _, err := record.ToRevisitRecord(ref); !errors.Is(err, ErrBlockUnavailable) {
		t.Errorf("ToRevisitRecord returned %v", err)
	}
	if _, err := record.Merge(record); !errors.Is(err, ErrBlockUnavailable) {
		t.Errorf("Merge returned %v", err)
	}
	data.Reset(strings.NewReader(raw))
	full, _, _, err := testDecoder().read(data)
	if err != nil {
		t.Fatal(err)
	}
	defer checkClose(t, full)
	if _, err := full.Merge(record); !errors.Is(err, ErrBlockUnavailable) {
		t.Errorf("Merge with header-only donor returned %v", err)
	}
}
