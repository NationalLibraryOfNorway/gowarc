// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/klauspost/compress/gzip"
)

func framingRecord() string {
	return headerOnlyWire("resource", "text/plain", "Content-Length: 5\r\n", "block") + "\r\n\r\n"
}

func TestRecordFramingOffsets(t *testing.T) {
	plain := framingRecord()
	compressed := string(headerOnlyGzip(t, plain))
	for _, headerOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("headerOnly=%t", headerOnly), func(t *testing.T) {
			opts := []WarcRecordOption{WithStrictValidation()}
			if headerOnly {
				opts = append(opts, WithHeaderOnly())
			}
			const start = 123
			const padding = "\n\r\r\n\n"
			records := []string{plain, compressed, compressed, plain}
			raw := padding + strings.Join(records, padding) + padding
			reader, err := NewReader(iotest.OneByteReader(strings.NewReader(raw)), ReaderConfig{Offset: start}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, reader)
			offset := int64(start + len(padding))
			for _, wire := range records {
				rec, err := reader.Next()
				if err != nil {
					t.Fatal(err)
				}
				if rec.Offset != offset || rec.Size != int64(len(wire)) || len(rec.Validation) != 0 {
					t.Errorf("got offset %d, size %d, validation %v, want %d, %d, none", rec.Offset, rec.Size, rec.Validation, offset, len(wire))
				}
				checkClose(t, rec)
				offset += int64(len(wire) + len(padding))
			}
			if rec, err := reader.Next(); err != io.EOF || rec.Offset != offset || rec.Size != 0 {
				t.Errorf("end at %d, size %d, error %v, want EOF at %d", rec.Offset, rec.Size, err, offset)
			}
		})
	}
}

func TestRecordFramingIterator(t *testing.T) {
	wire := framingRecord()
	for _, tc := range []struct {
		name, prefix, tail string
		want               error
	}{
		{"empty", "", "", nil},
		{"padding", "", "\r\n", nil},
		{"clean", wire, "", nil},
		{"trailing padding", wire, "\n\r", nil},
		{"leading junk", "", "x" + wire, ErrNoRecord},
		{"intervening junk", wire, "\r\n!" + wire, ErrNoRecord},
		{"trailing junk", wire, "\n?", ErrNoRecord},
		{"wrong prefix", wire, "WAR!", ErrNoRecord},
		{"short WARC", wire, "WARC", io.ErrUnexpectedEOF},
		{"short gzip", wire, "\x1f", io.ErrUnexpectedEOF},
		{"gzip signature", wire, "\x1f\x8b", io.ErrUnexpectedEOF},
		{"gzip tail", string(headerOnlyGzip(t, wire)), "WARC", io.ErrUnexpectedEOF},
	} {
		for _, recovery := range []bool{false, true} {
			for _, headerOnly := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/recovery=%t/headerOnly=%t", tc.name, recovery, headerOnly), func(t *testing.T) {
					opts := []WarcRecordOption{WithNoValidation()}
					wantErr := tc.want
					wantRecords := 0
					if tc.prefix != "" {
						wantRecords++
					}
					if recovery {
						opts = append(opts, WithRecordRecovery())
						if strings.HasSuffix(tc.tail, wire) {
							wantRecords++
							wantErr = nil
						}
					}
					if headerOnly {
						opts = append(opts, WithHeaderOnly())
					}
					const start = 17
					raw := tc.prefix + tc.tail
					reader, err := NewReader(strings.NewReader(strings.Repeat("x", start)+raw), ReaderConfig{Offset: start}, opts...)
					if err != nil {
						t.Fatal(err)
					}
					defer checkClose(t, reader)
					var count int
					var failure error
					for rec, err := range reader.Records() {
						if failure != nil {
							t.Fatal("iterator continued after failure")
						}
						if err != nil {
							failure = err
							wantOffset := int64(start + len(raw) - len(strings.TrimLeft(tc.tail, "\r\n")))
							if rec.WarcRecord != nil || rec.Offset != wantOffset {
								t.Errorf("got record %v at %d, want nil at %d", rec.WarcRecord, rec.Offset, wantOffset)
							}
							continue
						}
						checkClose(t, rec)
						count++
					}
					if count != wantRecords || !errors.Is(failure, wantErr) {
						t.Fatalf("got %d records and %v, want %d and %v", count, failure, wantRecords, wantErr)
					}
				})
			}
		}
	}
}

func TestRecordFramingUnmarshal(t *testing.T) {
	wire := framingRecord()
	compressed := headerOnlyGzip(t, wire)
	compressed[len(compressed)-8] ^= 1
	readErr := errors.New("storage failure")
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"partial magic", "WA", io.ErrUnexpectedEOF},
		{"version", "WARC/1.", io.ErrUnexpectedEOF},
		{"header", "WARC/1.1\r\nWARC-Type: res", io.ErrUnexpectedEOF},
		{"block", wire[:len(wire)-6], io.ErrUnexpectedEOF},
		{"marker", wire[:len(wire)-1], io.ErrUnexpectedEOF},
		{"gzip header", "\x1f\x8b\x08\x00\x00", io.ErrUnexpectedEOF},
		{"gzip trailer", string(compressed[:len(compressed)-1]), io.ErrUnexpectedEOF},
		{"gzip checksum", string(compressed), gzip.ErrChecksum},
		{"bad gzip", "\x1f\x8bxxxxxxxx", gzip.ErrHeader},
		{"read at boundary", "WA", readErr},
		{"read in header", "WARC/1.1\r\nWARC-Type: res", readErr},
		{"read in block", wire[:len(wire)-6], readErr},
		{"read in marker", wire[:len(wire)-1], readErr},
	} {
		for name, policy := range map[string]WarcRecordOption{"none": WithNoValidation(), "strict": WithStrictValidation()} {
			for _, headerOnly := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/headerOnly=%t", tc.name, name, headerOnly), func(t *testing.T) {
					opts := []WarcRecordOption{policy}
					if headerOnly {
						opts = append(opts, WithHeaderOnly())
					}
					var input io.Reader = strings.NewReader("\r\n" + tc.raw)
					if tc.want == readErr {
						input = io.MultiReader(input, iotest.ErrReader(readErr))
					}
					rec, offset, _, err := testDecoder(opts...).read(bufio.NewReader(input))
					if rec != nil || offset != 2 || !errors.Is(err, tc.want) {
						t.Fatalf("got record %v, offset %d, error %v, want nil, 2, %v", rec, offset, err, tc.want)
					}
				})
			}
		}
	}
}

func TestRecordRecoveryGap(t *testing.T) {
	const padding = "\r\n"
	const gap = "WAWAR!\x1fX\nW"
	plain := framingRecord()
	for _, wire := range []string{plain, string(headerOnlyGzip(t, plain))} {
		for _, policy := range []WarcRecordOption{WithNoValidation(), WithStrictValidation()} {
			input := iotest.OneByteReader(strings.NewReader(padding + gap + wire + padding + plain))
			reader, err := NewReader(input, ReaderConfig{Offset: 13}, WithRecordRecovery(), policy)
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, reader)
			rec, err := reader.Next()
			if err != nil {
				t.Fatal(err)
			}
			checkClose(t, rec)
			var skipped *SkippedBytesError
			if len(rec.Validation) != 1 || !errors.As(rec.Validation[0], &skipped) || skipped.Count != int64(len(gap)) {
				t.Fatalf("unexpected recovery findings: %v", rec.Validation)
			}
			if rec.Offset != 13+int64(len(padding+gap)) || rec.Size != int64(len(wire)) {
				t.Fatalf("unexpected span: offset %d, size %d", rec.Offset, rec.Size)
			}
			next, err := reader.Next()
			if err != nil {
				t.Fatal(err)
			}
			checkClose(t, next)
			if next.Offset != rec.Offset+rec.Size+int64(len(padding)) || len(next.Validation) != 0 {
				t.Fatalf("unexpected next record: %+v", next)
			}
		}
	}
}

func TestRecordRecoveryTruncation(t *testing.T) {
	for _, tail := range []string{"WARC", "\x1f", "WARC/1.1\r\n", "\x1f\x8b"} {
		data := bufio.NewReader(strings.NewReader("bad" + tail))
		rec, offset, _, err := testDecoder(WithRecordRecovery()).read(data)
		if rec != nil || offset != 3 || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("tail %q: got %v at %d, error %v", tail, rec, offset, err)
		}
	}
}

func TestFramingDiagnostics(t *testing.T) {
	wire := framingRecord()
	header := "WARC/1.1\r\nWARC-Type: resource\r\n"
	for _, tc := range []struct {
		raw    string
		stage  FramingStage
		detail string
	}{
		{"WARC", WARCSignature, "truncated WARC signature"},
		{"\x1f", GzipSignature, "truncated gzip signature"},
		{"\x1f\x8b", GzipHeader, "gzip header"},
		{"WARC/1.", RecordVersion, "WARC version"},
		{header, RecordHeader, "missing end of WARC header at line 3"},
		{header + "X: secret", RecordHeader, "missing newline in WARC header at line 3"},
		{header + " secret", RecordHeader, "unexpected end of header continuation at line 3"},
		{wire[:len(wire)-6], RecordBlock, "header 5, actual 3"},
		{wire[:len(wire)-4], RecordTerminator, "missing end of record marker"},
		{wire[:len(wire)-4] + "\n", RecordTerminator, "missing carriage return"},
		{wire[:len(wire)-4] + "\n\n", RecordTerminator, "missing carriage return"},
		{wire[:len(wire)-1], RecordTerminator, "incomplete end of record marker"},
	} {
		for _, opts := range [][]WarcRecordOption{nil, {WithHeaderOnly()}, {WithNoValidation()}} {
			_, _, _, err := testDecoder(opts...).read(bufio.NewReader(strings.NewReader(tc.raw)))
			var framing *RecordFramingError
			if !errors.As(err, &framing) || framing.Stage != tc.stage || !errors.Is(err, io.ErrUnexpectedEOF) ||
				!strings.Contains(err.Error(), tc.detail) || strings.Contains(err.Error(), "secret") {
				t.Errorf("want %s with %q, got %v", tc.stage, tc.detail, err)
			}
			var syntax *SyntaxError
			var length *ContentLengthError
			if tc.stage == RecordHeader && !errors.As(err, &syntax) || tc.stage == RecordBlock && !errors.As(err, &length) {
				t.Errorf("missing typed cause: %v", err)
			}
		}
	}
	_, offset, _, err := testDecoder(WithRecordRecovery()).read(bufio.NewReader(strings.NewReader("\r\njunk")))
	if offset != 2 || !errors.Is(err, ErrNoRecord) || !strings.Contains(err.Error(), "scanned 4 bytes") {
		t.Fatalf("failed scan at %d: %v", offset, err)
	}
}

func TestReaderPreservesBlocksWithoutValidation(t *testing.T) {
	const httpBody = "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"
	first := framingRecord()
	second := headerOnlyWire("response", ApplicationHttp, fmt.Sprintf("Content-Length: %d\r\n", len(httpBody)), httpBody) + "\r\n\r\n"
	empty := headerOnlyWire("resource", "text/plain", "Content-Length: 0\r\n", "") + "\r\n\r\n"
	plain := first + second + empty
	for _, tc := range []struct {
		name, input string
		mode        ReadMode
		opt         WarcRecordOption
	}{
		{"plain", plain, RecordAligned, WithNoValidation()},
		{"ignore-spec", plain, RecordAligned, WithSpecViolationPolicy(ErrIgnore)},
		{"aligned", string(gzipMembers(t, first, second, empty)), RecordAligned, WithNoValidation()},
		{"sequential", string(gzipMembers(t, plain)), Sequential, WithNoValidation()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewReader(strings.NewReader(tc.input), ReaderConfig{Mode: tc.mode}, tc.opt)
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, r)
			var records []Record
			for rec, err := range r.Records() {
				if err != nil {
					t.Fatal(err)
				}
				defer checkClose(t, rec)
				if len(records) == 0 {
					var out strings.Builder
					if _, err := WriteRecord(&out, rec.WarcRecord); err != nil || out.String() != first {
						t.Errorf("immediate round trip got %q, error %v, want %q", out.String(), err, first)
					}
				}
				records = append(records, rec)
			}
			if len(records) != 3 {
				t.Fatalf("got %d records, want 3", len(records))
			}
			for i, want := range []string{"block", httpBody, ""} {
				checkRaw(t, records[i].WarcRecord, want)
			}
		})
	}
}

func TestReaderBufferWithoutValidation(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct {
		name, tmp           string
		headerOnly, wantErr bool
	}{
		{"spill", dir, false, false},
		{"failure", missing, false, true},
		{"headers", missing, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []WarcRecordOption{WithNoValidation(), WithBufferMaxMemBytes(1), WithBufferTmpDir(tc.tmp)}
			if tc.headerOnly {
				opts = append(opts, WithHeaderOnly())
			}
			r, err := NewReader(strings.NewReader(framingRecord()), ReaderConfig{}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, r)
			rec, err := r.Next()
			if tc.wantErr {
				if !errors.Is(err, os.ErrNotExist) || rec.WarcRecord != nil {
					t.Fatalf("got %v, %v, want missing directory error", rec, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer checkClose(t, rec)
			if tc.headerOnly {
				if rec.WarcRecord.Block() != nil {
					t.Fatal("unexpected block")
				}
				return
			}
			checkRaw(t, rec.WarcRecord, "block")
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatalf("spill files %v, error %v", files, err)
			}
		})
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("files after close %v, error %v", files, err)
		}
	}
}

func TestPaddedContentLength(t *testing.T) {
	for _, policy := range []ErrorPolicy{ErrWarn, ErrFail} {
		wire := strings.Replace(framingRecord(), "Length: 5", "Length: 005", 1)
		r, err := NewReader(strings.NewReader(wire), ReaderConfig{}, WithSpecViolationPolicy(policy), WithFixContentLength(true), WithRepairReporting())
		if err != nil {
			t.Fatal(err)
		}
		rec, err := r.Next()
		if err != nil {
			t.Errorf("policy %v: %v", policy, err)
		} else {
			if got := rec.WarcRecord.WarcHeader().Get(ContentLength); got != "005" || len(rec.Validation) != 0 {
				t.Errorf("policy %v: length %q, findings %v", policy, got, rec.Validation)
			}
			checkClose(t, rec)
		}
		checkClose(t, r)
	}
}

func BenchmarkReaderBuffering(b *testing.B) {
	body := strings.Repeat("x", 64<<10)
	wire := headerOnlyWire("resource", "text/plain", fmt.Sprintf("Content-Length: %d\r\n", len(body)), body) + "\r\n\r\n"
	for _, limit := range []int64{1 << 20, 1} {
		for _, tc := range []struct {
			name string
			opts []WarcRecordOption
		}{
			{"default", nil},
			{"disabled", []WarcRecordOption{WithNoValidation()}},
			{"headers", []WarcRecordOption{WithNoValidation(), WithHeaderOnly()}},
		} {
			b.Run(fmt.Sprintf("%s/limit=%d", tc.name, limit), func(b *testing.B) {
				opts := append(tc.opts, WithBufferMaxMemBytes(limit))
				b.SetBytes(int64(len(wire)))
				b.ReportAllocs()
				for b.Loop() {
					r, err := NewReader(strings.NewReader(wire), ReaderConfig{}, opts...)
					if err != nil {
						b.Fatal(err)
					}
					rec, err := r.Next()
					if err != nil {
						b.Fatal(err)
					}
					checkClose(b, rec)
					checkClose(b, r)
				}
			})
		}
	}
}

func BenchmarkUnvalidatedBlock(b *testing.B) {
	for _, size := range []int{64 << 10, 1 << 20} {
		body := strings.Repeat("x", size)
		wire := headerOnlyWire("resource", "text/plain", fmt.Sprintf("Content-Length: %d\r\n", size), body) + "\r\n\r\n"
		want := repairDigest(body)
		for _, storage := range []string{"mem", "spill"} {
			limit := int64(1 << 20)
			if storage == "spill" {
				limit = 1
			}
			opts := []WarcRecordOption{WithNoValidation(), WithBufferMaxMemBytes(limit)}
			for _, op := range []string{"read", "write", "digest"} {
				b.Run(fmt.Sprintf("%dK/%s/%s", size>>10, storage, op), func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(len(wire)))
					for b.Loop() {
						r, err := NewReader(strings.NewReader(wire), ReaderConfig{}, opts...)
						if err != nil {
							b.Fatal(err)
						}
						rec, err := r.Next()
						if err != nil {
							b.Fatal(err)
						}
						switch op {
						case "write":
							n, err := WriteRecord(io.Discard, rec.WarcRecord)
							if err != nil || n != int64(len(wire)) {
								b.Fatal(n, err)
							}
						case "digest":
							if got := rec.WarcRecord.Block().BlockDigest(); got != want {
								b.Fatalf("digest %q, want %q", got, want)
							}
						}
						if err := rec.Close(); err != nil {
							b.Fatal(err)
						}
						if err := r.Close(); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
